package repository

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// 余额在途预留：
//   - billing:inflight:{uid}      ZSET  member=requestID score=过期时间(ms)
//   - billing:inflight_amt:{uid}  HASH  field=requestID value=预留金额(USD)
//
// 两个 key 使用同一 hash tag，保证 Redis Cluster 下 Lua 可同时访问。
const (
	billingInflightKeyPrefix    = "billing:inflight:"
	billingInflightAmtKeyPrefix = "billing:inflight_amt:"
)

func billingTransferKey(userID int64) string {
	return fmt.Sprintf("billing:transfer:{%d}", userID)
}

func billingInflightKeys(userID int64) (string, string) {
	return fmt.Sprintf("%s{%d}", billingInflightKeyPrefix, userID),
		fmt.Sprintf("%s{%d}", billingInflightAmtKeyPrefix, userID)
}

// 订阅 / API Key 维度在途预留（确定金额费用）：
//   - billing:inflight_scope:{scope}      ZSET  member=requestID score=过期时间(ms)
//   - billing:inflight_scope_amt:{scope}  HASH  field=requestID value=预留金额(USD)
//
// 过期清理、续期与释放语义与余额维度相同。
const (
	billingInflightScopeKeyPrefix    = "billing:inflight_scope:"
	billingInflightScopeAmtKeyPrefix = "billing:inflight_scope_amt:"
)

func billingInflightScopeKeys(scope string) (string, string) {
	return billingInflightScopeKeyPrefix + "{" + scope + "}", billingInflightScopeAmtKeyPrefix + "{" + scope + "}"
}

// 同一对 key 中可能有不同期限的请求。短请求不得缩短其他请求的生存期。
const extendInflightTTL = `
		for i = 1, 2 do
			if redis.call('PTTL', KEYS[i]) < ttl then
				redis.call('PEXPIRE', KEYS[i], ttl)
			end
		end
`

var (
	// KEYS: zset, hash, [个人转入锁]。ARGV: now_ms, expire_at_ms, member, amount, ttl_ms, [balance]。
	// 余额预留在已有请求时校验余额。额度预留返回原合计，由调用方核对权威用量。
	reserveInflightScript = redis.NewScript(`
		if KEYS[3] and redis.call('EXISTS', KEYS[3]) == 1 then return {-1, '0'} end
		local now = tonumber(ARGV[1])
		local expired = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', now)
		if #expired > 0 then
			redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
			redis.call('HDEL', KEYS[2], unpack(expired))
		end
		-- pg: callers read wallet and key holds together with settled usage
		-- in SQL. Other key readers still need to see every shadow.
		local durable = string.sub(ARGV[3],1,3) == 'pg:'
		local sum, mirrored = 0, 0
		if KEYS[3] or durable then
			local vals = redis.call('HGETALL', KEYS[2])
			for i = 1, #vals, 2 do
				local amount = tonumber(vals[i+1]) or 0
				if string.sub(vals[i],1,3) == 'pg:' then
					mirrored = mirrored + amount
				else
					sum = sum + amount
				end
			end
			if string.sub(ARGV[3],1,4) == 'net:' then mirrored = 0 end
			if not durable and redis.call('ZCARD', KEYS[1]) > 0
				and math.floor(tonumber(ARGV[6])*1e8+0.5) < math.floor((sum+mirrored+tonumber(ARGV[4]))*1e8+0.5) then
				return {0, tostring(sum)}
			end
		else
			local vals = redis.call('HVALS', KEYS[2])
			for i = 1, #vals do sum = sum + (tonumber(vals[i]) or 0) end
		end
		redis.call('ZADD', KEYS[1], tonumber(ARGV[2]), ARGV[3])
		redis.call('HSET', KEYS[2], ARGV[3], ARGV[4])
		local ttl = tonumber(ARGV[5])
	` + extendInflightTTL + `
		if KEYS[3] then return {1, tostring(sum)} end
		return tostring(sum)
	`)

	// KEYS: [1]=zset [2]=hash  ARGV: [1]=member [2]=expire_at_ms [3]=key_ttl_ms [4]=now_ms
	// 仅当成员仍存在且尚未过期（score > now）时续期（XX），并把两个 key 的 TTL 至少延长到 key_ttl_ms。
	// 已过期但尚未被惰性清理的成员不得被复活：顺手清掉并返回 0。
	renewInflightBalanceScript = redis.NewScript(`
		local score = redis.call('ZSCORE', KEYS[1], ARGV[1])
		if not score then
			return 0
		end
		if tonumber(score) <= tonumber(ARGV[4]) or redis.call('HEXISTS', KEYS[2], ARGV[1]) == 0 then
			redis.call('ZREM', KEYS[1], ARGV[1])
			redis.call('HDEL', KEYS[2], ARGV[1])
			return 0
		end
		redis.call('ZADD', KEYS[1], 'XX', tonumber(ARGV[2]), ARGV[1])
		local ttl = tonumber(ARGV[3])
	` + extendInflightTTL + `
		return 1
	`)

	releaseInflightBalanceScript = redis.NewScript(`
		redis.call('ZREM', KEYS[1], ARGV[1])
		redis.call('HDEL', KEYS[2], ARGV[1])
		return 1
	`)
)

// ReserveInflightBalance 实现 service.InflightBalanceReservationCache。
func (c *billingCache) ReserveInflightBalance(ctx context.Context, userID int64, requestID string, amount, balance float64, ttl time.Duration) (bool, float64, error) {
	zkey, hkey := billingInflightKeys(userID)
	now := time.Now().UnixMilli()
	ttlMs := ttl.Milliseconds()
	if ttlMs <= 0 {
		ttlMs = 1
	}
	res, err := reserveInflightScript.Run(ctx, c.rdb, []string{zkey, hkey, billingTransferKey(userID)},
		now,
		now+ttlMs,
		requestID,
		strconv.FormatFloat(amount, 'f', -1, 64),
		ttlMs,
		strconv.FormatFloat(balance, 'f', -1, 64),
	).Slice()
	if err != nil {
		return false, 0, err
	}
	if len(res) < 2 {
		return false, 0, fmt.Errorf("unexpected inflight reservation reply: %v", res)
	}
	allowed, _ := res[0].(int64)
	if allowed == -1 {
		return false, 0, service.ErrTeamDepositInProgress
	}
	var sum float64
	if s, ok := res[1].(string); ok {
		sum, _ = strconv.ParseFloat(s, 64)
	}
	return allowed == 1, sum, nil
}

// ReleaseInflightBalance 实现 service.InflightBalanceReservationCache。
func (c *billingCache) ReleaseInflightBalance(ctx context.Context, userID int64, requestID string) error {
	zkey, hkey := billingInflightKeys(userID)
	return releaseInflightBalanceScript.Run(ctx, c.rdb, []string{zkey, hkey}, requestID).Err()
}

// RenewInflightBalance 实现 service.InflightBalanceReservationRenewer。
func (c *billingCache) RenewInflightBalance(ctx context.Context, userID int64, requestID string, ttl time.Duration) (bool, error) {
	zkey, hkey := billingInflightKeys(userID)
	return c.renewInflight(ctx, zkey, hkey, requestID, ttl)
}

func (c *billingCache) RenewInflightScope(ctx context.Context, scope, requestID string, ttl time.Duration) (bool, error) {
	zkey, hkey := billingInflightScopeKeys(scope)
	return c.renewInflight(ctx, zkey, hkey, requestID, ttl)
}

func (c *billingCache) renewInflight(ctx context.Context, zkey, hkey, requestID string, ttl time.Duration) (bool, error) {
	ttlMs := ttl.Milliseconds()
	if ttlMs <= 0 {
		ttlMs = 1
	}
	now := time.Now().UnixMilli()
	n, err := renewInflightBalanceScript.Run(ctx, c.rdb, []string{zkey, hkey}, requestID, now+ttlMs, ttlMs, now).Int64()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ReserveInflightScope 实现 service.InflightScopeReservationCache。
func (c *billingCache) ReserveInflightScope(ctx context.Context, scope, requestID string, amount float64, ttl time.Duration) (float64, error) {
	zkey, hkey := billingInflightScopeKeys(scope)
	now := time.Now().UnixMilli()
	ttlMs := ttl.Milliseconds()
	if ttlMs <= 0 {
		ttlMs = 1
	}
	res, err := reserveInflightScript.Run(ctx, c.rdb, []string{zkey, hkey},
		now,
		now+ttlMs,
		requestID,
		strconv.FormatFloat(amount, 'f', -1, 64),
		ttlMs,
	).Text()
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(res, 64)
}

// ReleaseInflightScope 实现 service.InflightScopeReservationCache。
func (c *billingCache) ReleaseInflightScope(ctx context.Context, scope, requestID string) error {
	zkey, hkey := billingInflightScopeKeys(scope)
	return releaseInflightBalanceScript.Run(ctx, c.rdb, []string{zkey, hkey}, requestID).Err()
}

var (
	_ service.InflightBalanceReservationCache   = (*billingCache)(nil)
	_ service.InflightBalanceReservationRenewer = (*billingCache)(nil)
	_ service.InflightScopeReservationCache     = (*billingCache)(nil)
)

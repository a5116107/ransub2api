//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/suite"
)

type SessionLimitCacheSuite struct {
	IntegrationRedisSuite
	cache service.SessionLimitCache
}

func (s *SessionLimitCacheSuite) SetupTest() {
	s.IntegrationRedisSuite.SetupTest()
	s.cache = NewSessionLimitCache(s.rdb, 5)
}

// TestUnregisterSession_FreesSlotForNewSession 复现并验证修复场景：
// max_sessions=1 的账号上，会话 A 注册后若请求转发失败，会话槽会被 A 占住
// 整个空闲超时窗口（默认 5 分钟），导致窗口内新会话 B 全部被拒。
// UnregisterSession 必须立即释放槽位，让 B 无需等待空闲超时即可注册。
func (s *SessionLimitCacheSuite) TestUnregisterSession_FreesSlotForNewSession() {
	const accountID = int64(101)
	maxSessions := 1
	idleTimeout := 5 * time.Minute

	// 会话 A 注册成功（请求开始转发）
	allowed, undo, err := s.cache.RegisterSession(s.ctx, accountID, "session-A", maxSessions, idleTimeout)
	s.RequireNoError(err, "RegisterSession A")
	s.True(allowed, "首个会话应被允许")

	// 转发失败后的新会话 B 在空闲超时窗口内被拒（修复前的行为）
	allowed, _, err = s.cache.RegisterSession(s.ctx, accountID, "session-B", maxSessions, idleTimeout)
	s.RequireNoError(err, "RegisterSession B before release")
	s.False(allowed, "槽位被 A 占用时新会话应被拒绝")

	// 请求最终失败：立即释放 A 的会话注册（不等待空闲超时）
	s.RequireNoError(undo(s.ctx, false), "UnregisterSession A")

	// A 释放后 B 立即可注册，无需等待空闲超时
	allowed, _, err = s.cache.RegisterSession(s.ctx, accountID, "session-B", maxSessions, idleTimeout)
	s.RequireNoError(err, "RegisterSession B after release")
	s.True(allowed, "释放后新会话应立即可注册")

	count, err := s.cache.GetActiveSessionCount(s.ctx, accountID)
	s.RequireNoError(err, "GetActiveSessionCount")
	s.Equal(1, count, "释放后活跃会话数应为 1（仅 B）")
}

// TestUnregisterSession_IdempotentAndMissing 验证释放操作幂等：
// 重复释放与释放不存在的会话均不应报错。
func (s *SessionLimitCacheSuite) TestUnregisterSession_IdempotentAndMissing() {
	const accountID = int64(102)

	_, undo, err := s.cache.RegisterSession(s.ctx, accountID, "missing", 1, time.Minute)
	s.Require().NoError(err)
	s.Require().NotNil(undo)
	s.Require().NoError(s.rdb.Del(s.ctx, sessionLimitKey(accountID)).Err())
	s.RequireNoError(undo(s.ctx, false), "释放不存在的会话")
	s.RequireNoError(undo(s.ctx, false), "重复释放")
	_, empty, err := s.cache.RegisterSession(s.ctx, accountID, "", 1, time.Minute)
	s.Require().NoError(err)
	s.Nil(empty, "空 sessionUUID 应为 no-op")
}

// TestUnregisterSession_OnlyTargetsSpecifiedSession 验证释放只影响目标会话，
// 不影响同账号上的其他活跃会话。
func (s *SessionLimitCacheSuite) TestUnregisterSession_OnlyTargetsSpecifiedSession() {
	const accountID = int64(103)
	maxSessions := 2
	idleTimeout := 5 * time.Minute

	var undo service.SessionFinalizer
	for _, sid := range []string{"session-A", "session-B"} {
		allowed, finish, err := s.cache.RegisterSession(s.ctx, accountID, sid, maxSessions, idleTimeout)
		s.RequireNoError(err, "RegisterSession "+sid)
		if sid == "session-A" {
			undo = finish
		}
		s.True(allowed)
	}

	s.RequireNoError(undo(s.ctx, false), "UnregisterSession A")

	active, err := s.cache.IsSessionActive(s.ctx, accountID, "session-A")
	s.RequireNoError(err, "IsSessionActive A")
	s.False(active, "A 应已释放")

	active, err = s.cache.IsSessionActive(s.ctx, accountID, "session-B")
	s.RequireNoError(err, "IsSessionActive B")
	s.True(active, "B 不应受影响")
}

func (s *SessionLimitCacheSuite) TestStreamOnlyQueueRollback() {
	const id = int64(104)
	register := func(session string) service.SessionFinalizer {
		allowed, undo, err := s.cache.RegisterSession(s.ctx, id, session, 1, time.Minute)
		s.Require().NoError(err)
		s.Require().True(allowed)
		return undo
	}
	undo := register("new")
	s.Require().NotNil(undo)
	s.Require().NoError(undo(s.ctx, false))
	s.Require().NoError(undo(s.ctx, false))
	undo = register("active")
	s.Require().NotNil(undo)
	s.Require().NoError(undo(s.ctx, true))
	s.Nil(register("active"), "a queued refresh must not own the previous session")
	s.Require().NoError(undo(s.ctx, false))
	allowed, rollback, err := s.cache.RegisterSession(s.ctx, id, "other", 1, time.Minute)
	s.Require().NoError(err)
	s.False(allowed)
	s.Nil(rollback)
	s.Require().NoError(s.rdb.Del(s.ctx, sessionLimitKey(id)).Err())
	undo = register("active")
	s.Require().NotNil(undo)
	s.Require().NoError(s.cache.RefreshSession(s.ctx, id, "active", time.Minute))
	s.Require().NoError(undo(s.ctx, false))
	active, err := s.cache.IsSessionActive(s.ctx, id, "active")
	s.Require().NoError(err)
	s.True(active)
}

func (s *SessionLimitCacheSuite) TestStreamOnlyRecreatedSession() {
	const id = int64(105)
	key := sessionLimitKey(id)
	register := func() service.SessionFinalizer {
		allowed, undo, err := s.cache.RegisterSession(s.ctx, id, "same", 1, time.Minute)
		s.Require().NoError(err)
		s.Require().True(allowed)
		s.Require().NotNil(undo)
		return undo
	}
	old := register()
	score, err := s.rdb.ZScore(s.ctx, key, "same").Result()
	s.Require().NoError(err)
	s.Require().NoError(old(s.ctx, false))
	current := register()
	// Force identical Redis time scores: an earlier cleanup must not take a
	// later request's registration even if the server clock repeats.
	s.Require().NoError(s.rdb.Do(s.ctx, "ZADD", key, score, "same").Err())
	s.Require().NoError(old(s.ctx, false))
	active, err := s.cache.IsSessionActive(s.ctx, id, "same")
	s.Require().NoError(err)
	s.Require().True(active, "old rollback removed the recreated session")
	s.Require().NoError(current(s.ctx, false))
	count, err := s.cache.GetActiveSessionCount(s.ctx, id)
	s.Require().NoError(err)
	s.Zero(count)
}

func (s *SessionLimitCacheSuite) TestStreamOnlyConcurrentSessions() {
	for i, served := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		id := int64(110 + i)
		keys := sessionLimitKeys(id, "same")
		register := func() service.SessionFinalizer {
			allowed, finish, err := s.cache.RegisterSession(s.ctx, id, "same", 1, time.Minute)
			s.Require().NoError(err)
			s.Require().True(allowed)
			s.Require().NotNil(finish)
			return finish
		}
		a, b := register(), register()
		s.Require().NoError(a(s.ctx, served[0]))
		s.Require().NoError(a(s.ctx, false))
		count, err := s.cache.GetActiveSessionCount(s.ctx, id)
		s.Require().NoError(err)
		s.Equal(1, count, "one outstanding request")
		s.Require().NoError(b(s.ctx, served[1]))
		active, err := s.cache.IsSessionActive(s.ctx, id, "same")
		s.Require().NoError(err)
		s.Equal(served[0] || served[1], active)
		n, err := s.rdb.Exists(s.ctx, keys[1]).Result()
		s.Require().NoError(err)
		s.Zero(n)
	}
}

func (s *SessionLimitCacheSuite) TestStreamOnlyLegacyRefresh() {
	const id = int64(115)
	key := sessionLimitKey(id)
	_, finish, err := s.cache.RegisterSession(s.ctx, id, "same", 1, time.Minute)
	s.Require().NoError(err)
	s.Require().NotNil(finish)
	score, err := s.rdb.ZScore(s.ctx, key, "same").Result()
	s.Require().NoError(err)
	second := int64(score) + 1
	// Old integer cutoffs: still active the previous second, gone at equality.
	before, err := s.rdb.Do(s.ctx, "ZCOUNT", key, "-inf", second-1).Int()
	s.Require().NoError(err)
	s.Zero(before)
	at, err := s.rdb.Do(s.ctx, "ZCOUNT", key, "-inf", second).Int()
	s.Require().NoError(err)
	s.Equal(1, at)
	s.Require().NoError(s.rdb.Do(s.ctx, "ZADD", key, second, "same").Err())
	s.Require().NoError(finish(s.ctx, false))
	active, err := s.cache.IsSessionActive(s.ctx, id, "same")
	s.Require().NoError(err)
	s.True(active)
}

func TestSessionLimitCacheSuite(t *testing.T) {
	suite.Run(t, new(SessionLimitCacheSuite))
}

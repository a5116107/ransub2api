//go:build unit

package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const poolListTestPath = "/api/v1/admin/accounts/upstream-pools"

var poolListReadError = errors.New("synthetic pool read failure")

type poolListUsers struct{ scopedRouteUsers }

type poolListSettings struct{ scopedRouteModelSettings }

func (*poolListSettings) GetValue(context.Context, string) (string, error) {
	return "", service.ErrSettingNotFound
}

func (*poolListUsers) GetByID(_ context.Context, id int64) (*service.User, error) {
	u := &service.User{ID: id, Role: service.RoleAdmin, Status: service.StatusActive}
	if id == 10 {
		u.Role, u.ObserverGroupIDs = service.RoleObserver, []int64{6}
	}
	return u, nil
}

type poolListAccounts struct {
	service.AccountRepository
	calls [][]int64
	err   error
}

func (a *poolListAccounts) GetByIDs(_ context.Context, ids []int64) ([]*service.Account, error) {
	a.calls = append(a.calls, append([]int64(nil), ids...))
	if a.err != nil {
		return nil, a.err
	}
	accounts := make([]*service.Account, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		accounts = append(accounts, &service.Account{ID: id, Name: "current account", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Concurrency: 4, GroupIDs: []int64{6}, Credentials: map[string]any{"api_key": "synthetic-live-credential"}})
	}
	return accounts, nil
}

type poolListChannels struct {
	service.ChannelRepository
	service.UpstreamChannelRepository
	calls  [][]int64
	failAt int
}

func (r *poolListChannels) ReadUpstreamChannelBindings(_ context.Context, ids []int64) ([]service.UpstreamChannelBinding, error) {
	r.calls = append(r.calls, append([]int64(nil), ids...))
	if len(r.calls) == r.failAt {
		return nil, poolListReadError
	}
	return []service.UpstreamChannelBinding{{AccountID: ids[0], ChannelID: 77, Revision: 3}}, nil
}

type poolListLoad struct {
	service.ConcurrencyCache
	calls   [][]int64
	err     error
	missing bool
}

func (l *poolListLoad) GetAccountConcurrencyBatch(_ context.Context, ids []int64) (map[int64]int, error) {
	l.calls = append(l.calls, append([]int64(nil), ids...))
	counts := make(map[int64]int, len(ids))
	for _, id := range ids {
		if id == 12 && l.missing {
			continue
		}
		counts[id] = 0
		if id == 12 {
			counts[id] = 2
		}
	}
	return counts, l.err
}

func TestUpstreamPoolListRegisteredRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name   string
		who    string
		status int
	}{
		{"administrator JWT", "admin", 200}, {"unrestricted key", "key", 200},
		{"observer", "observer", 403}, {"restricted key", "restricted", 403}, {"no credentials", "", 401},
		{"100 pools sharing accounts", "admin", 200}, {"empty", "admin", 200}, {"pool query fails", "admin", 500}, {"bad document", "admin", 500},
		{"account lookup fails", "admin", 500}, {"directory not wired", "admin", 503},
		{"directory repository unavailable", "admin", 503}, {"binding query fails atomically", "admin", 500},
		{"concurrency unknown", "admin", 200}, {"concurrency count missing", "admin", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			users := &poolListUsers{}
			userService := service.NewUserService(users, nil, nil, nil)
			settings := service.NewSettingService(&poolListSettings{}, nil)
			store := &scopedRouteKeys{}
			settings.SetScopedAdminKeyRepository(store)
			key, _, err := settings.CreateScopedAdminKey(ctx, service.ScopedAdminKeyInput{Name: "fixture key", Enabled: true, ConfirmFullAccess: true, Policy: adminaccess.Policy{FullAccess: true}}, 9)
			require.NoError(t, err)
			if tc.who == "restricted" {
				store.item.Policy = adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"accounts.read"}, GroupIDs: []int64{6}, AccountTypes: []string{"apikey"}}}}
			}
			cfg := &config.Config{JWT: config.JWTConfig{Secret: "only-for-pool-route-fixture", ExpireHour: 1}}
			auth := service.NewAuthService(nil, users, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
			db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			accounts := &poolListAccounts{}
			probe := service.NewUpstreamBillingProbeService(accounts, nil, nil)
			probe.SetLeaderLock(nil, db)
			t.Cleanup(probe.Stop)
			if tc.name == "account lookup fails" {
				accounts.err = poolListReadError
			}
			loads := poolListLoad{missing: tc.name == "concurrency count missing"}
			if tc.name == "concurrency unknown" {
				loads.err = poolListReadError
			}
			slots := service.NewConcurrencyService(&loads)
			t.Cleanup(slots.StopAPIKeyQueue)
			account := adminhandler.NewAccountHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, slots, nil, nil, nil, nil)
			account.SetUpstreamBillingProbeService(probe)
			channels := &poolListChannels{}
			if tc.name == "binding query fails atomically" {
				channels.failAt = 2
			}
			var channelRepo service.ChannelRepository = channels
			if tc.name == "directory repository unavailable" {
				channelRepo = nil
			}
			var directory *service.ChannelService
			if tc.name != "directory not wired" {
				directory = service.NewChannelService(channelRepo, nil, nil, nil, nil)
			}
			r := gin.New()
			RegisterAdminRoutes(r.Group("/api/v1"), &handler.Handlers{Admin: &handler.AdminHandlers{Account: account, Channel: adminhandler.NewChannelHandler(directory, nil, nil)}}, middleware.NewAdminAuthMiddleware(auth, userService, settings, nil), middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }), nil, nil, nil)
			poolRoutes := map[string]string{}
			for _, registered := range r.Routes() {
				if registered.Path == poolListTestPath || strings.HasPrefix(registered.Path, poolListTestPath+"/") {
					poolRoutes[registered.Method] = registered.Path
				}
			}
			require.Equal(t, map[string]string{"GET": poolListTestPath, "PUT": poolListTestPath + "/:id"}, poolRoutes)
			if tc.status != 401 && tc.status != 403 {
				query := mock.ExpectQuery("SELECT id,revision,name,config FROM upstream_pools WHERE ($1::bigint=0 OR id=$1) ORDER BY id").WithArgs(0)
				rows := sqlmock.NewRows([]string{"id", "revision", "name", "config"})
				switch tc.name {
				case "pool query fails":
					query.WillReturnError(poolListReadError)
				case "empty":
					query.WillReturnRows(rows)
				case "100 pools sharing accounts":
					for id := int64(1); id <= 100; id++ {
						rows.AddRow(id, 1, fmt.Sprint(id), fmt.Sprintf(`{"lines":[{"account_id":12},{"account_id":%d},{"account_id":12}]}`, 100+id))
					}
					query.WillReturnRows(rows)
				case "bad document":
					query.WillReturnRows(rows.AddRow(3, 7, "invalid", `{"lines":[null],"name":true}`))
				default:
					doc := `{"id":99,"revision":99,"name":"saved pool","base_url":"https://supplier.test.invalid/api","in_use":999,"upstream_channel_id":999,"lines":[{"account_id":11,"in_use":999,"api_key":"synthetic-import-key","initial_models":["synthetic-import-model"],"provenance":{"secret":"synthetic-provenance"}},{"account_id":12},{"account_id":11}]}`
					rows.AddRow(3, 7, "current pool", doc)
					if channels.failAt != 0 {
						lines := []service.UpstreamLine{}
						for id := int64(20); id < 130; id++ {
							lines = append(lines, service.UpstreamLine{AccountID: id})
						}
						raw, err := json.Marshal(service.UpstreamPool{Lines: lines})
						require.NoError(t, err)
						rows.AddRow(5, 1, "another pool", raw)
					}
					query.WillReturnRows(rows)
				}
			}
			req := httptest.NewRequest("GET", poolListTestPath, nil)
			switch tc.who {
			case "key", "restricted":
				req.Header.Set("x-api-key", key)
			case "admin", "observer":
				uid := int64(9)
				if tc.who == "observer" {
					uid = 10
				}
				u, err := users.GetByID(ctx, uid)
				require.NoError(t, err)
				token, err := auth.GenerateToken(ctx, u)
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+token)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			require.NoError(t, mock.ExpectationsWereMet())
			if tc.who != "admin" || tc.name == "administrator JWT" {
				write := httptest.NewRequest("PUT", poolListTestPath+"/3", strings.NewReader(`{"revision":1,"name":"new pool","concurrency":2}`))
				write.Header = req.Header.Clone()
				out := httptest.NewRecorder()
				r.ServeHTTP(out, write)
				want := 503 // An unrestricted admin still needs authoritative capacity.
				if tc.status == 401 || tc.status == 403 {
					want = tc.status
				}
				require.Equal(t, want, out.Code, out.Body.String())
				require.NoError(t, mock.ExpectationsWereMet())
			}
			for _, absent := range []string{"synthetic-import-key", "synthetic-live-credential", "synthetic-import-model", "synthetic-provenance", "api_key", "initial_models", "provenance", "upstream_channel_id"} {
				require.NotContains(t, w.Body.String(), absent)
			}
			if channels.failAt != 0 {
				require.Len(t, channels.calls, 2)
				require.Len(t, channels.calls[0], 100)
				require.Len(t, channels.calls[1], 12)
				require.Equal(t, channels.calls, accounts.calls, "account reads must reuse the same unique bounded batches across pools")
			}
			if tc.status != 200 {
				require.NotContains(t, w.Body.String(), "saved pool")
				if channels.failAt == 0 {
					require.Empty(t, channels.calls)
				}
				return
			}
			if tc.name == "empty" {
				require.JSONEq(t, `{"code":0,"message":"success","data":{"items":[],"bindings":{}}}`, w.Body.String())
				require.Empty(t, channels.calls)
				return
			}
			var out struct {
				Data struct {
					Items    []service.UpstreamPool
					Bindings map[int64]service.UpstreamChannelBinding
				}
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
			if tc.name == "100 pools sharing accounts" {
				require.Len(t, out.Data.Items, 100)
				require.Len(t, accounts.calls, 2)
				require.Len(t, accounts.calls[0], 100)
				require.Equal(t, []int64{200}, accounts.calls[1])
				require.Equal(t, accounts.calls, loads.calls)
				require.Equal(t, accounts.calls, channels.calls)
				for i, pool := range out.Data.Items {
					require.EqualValues(t, i+1, pool.ID)
					require.Len(t, pool.Lines, 3)
					for j, line := range pool.Lines {
						require.Equal(t, []int64{12, int64(101 + i), 12}[j], line.AccountID)
						require.NotNil(t, line.InUse)
						require.Equal(t, []int{2, 0, 2}[j], *line.InUse)
					}
				}
				return
			}
			require.Len(t, out.Data.Items, 1)
			p := out.Data.Items[0]
			require.EqualValues(t, 3, p.ID)
			require.EqualValues(t, 7, p.Revision)
			require.Equal(t, "current pool", p.Name)
			require.Equal(t, "https://supplier.test.invalid/api", p.BaseURL)
			require.Nil(t, p.InUse)
			require.Len(t, p.Lines, 3)
			for i, l := range p.Lines {
				require.Equal(t, "current account", l.Name)
				require.Equal(t, []int64{6}, l.GroupIDs)
				if loads.err != nil || loads.missing {
					require.Nil(t, l.InUse)
				} else {
					require.NotNil(t, l.InUse, fmt.Sprintf("line %d", i))
					require.Equal(t, []int{0, 2, 0}[i], *l.InUse)
				}
			}
			require.Equal(t, [][]int64{{11, 12}}, channels.calls)
			require.Equal(t, channels.calls, accounts.calls)
			require.EqualValues(t, 77, out.Data.Bindings[11].ChannelID)
			require.EqualValues(t, 3, out.Data.Bindings[11].Revision)
		})
	}
}

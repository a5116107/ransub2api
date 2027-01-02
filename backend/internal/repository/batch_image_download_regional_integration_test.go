//go:build integration

package repository

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBatchImageDownloadRegionalAuxiliaryLifecycle(t *testing.T) {
	const (
		meta  = "/v1beta/files/result"
		media = meta + ":download"
		list  = "/storage/v1/b/bucket/o?prefix=output%2F"
		first = "/storage/v1/b/bucket/o/output%2F1.jsonl?alt=media"
		last  = "/storage/v1/b/bucket/o/output%2F2.jsonl?alt=media"
		cover = `{"key":"cover","response":{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"Zmlyc3Q="}}]}}]}}`
	)
	for _, tc := range []struct {
		name    string
		vertex  bool
		paths   []string
		wantErr error
	}{
		{"gemini", false, []string{meta, media}, nil},
		{"vertex", true, []string{list, first, last}, nil},
		{"denied-before-provider", false, nil, service.ErrBatchImageRouteUnavailable},
		{"revoked-after-metadata", false, []string{meta}, service.ErrBatchImageRouteUnavailable},
		{"revoked-after-match", true, []string{list, first}, service.ErrBatchImageRouteUnavailable},
		{"truncated-after-match", false, []string{meta, media}, service.ErrBatchImageDownloadFailed},
	} {
		kinds := []string{"item", "zip"}
		if tc.wantErr == nil {
			kinds = append(kinds, "zip-write-failure")
		}
		for _, kind := range kinds {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				ctx := t.Context()
				cache := userLiveLoadRegionalCache(t, false)
				accountID := newUserLiveLoadAccount(t, 0)
				accountType, credentials, outputRef := service.AccountTypeAPIKey, `{"api_key":"local"}`, "files/result"
				if tc.vertex {
					accountType, credentials, outputRef = service.AccountTypeServiceAccount, `{"service_account_json":{"project_id":"local","client_email":"local@example.invalid","private_key":"unused"}}`, "gs://bucket/output/"
				}
				_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET platform=$1,type=$2,credentials=$3,schedulable=$4 WHERE id=$5`, service.PlatformGemini, accountType, credentials, tc.name != "denied-before-provider", accountID)
				require.NoError(t, err)
				accounts := NewAccountRepository(integrationEntClient, integrationDB, nil)
				account, err := accounts.GetByID(ctx, accountID)
				require.NoError(t, err)

				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var data string
					switch r.URL.RequestURI() {
					case meta:
						data = `{"mimeType":"application/jsonl"}`
					case media, first:
						data = cover + "\n"
						if tc.name == "truncated-after-match" {
							w.Header().Set("Content-Length", strconv.Itoa(len(data)+1))
						}
					case list:
						data = `{"items":[{"name":"output/2.jsonl"},{"name":"output/1.jsonl"}]}`
					case last:
						data = `{"key":"other"}`
					default:
						http.NotFound(w, r)
						return
					}
					_, _ = io.WriteString(w, data)
				}))
				defer server.Close()
				client := *server.Client()
				rdb := testRedis(t)
				checkPermit := func(want int64) {
					t.Helper()
					n, err := rdb.ZCard(ctx, defaultBatchImageDownloadActivePrefix+"1001").Result()
					require.NoError(t, err)
					require.Equal(t, want, n)
				}
				defer checkPermit(0)
				tracked := func() {
					t.Helper()
					checkPermit(1)
					require.Equal(t, 1, regionalBatchImageAuxiliaryRequestCount(t, accountID))
				}
				var poolID int64
				primary := NewRegionalSlotAuthority(integrationDB)
				checkPool := func(request string, want bool) {
					t.Helper()
					require.Positive(t, poolID)
					// Pooled request identities remain unique even after release.
					request += ":" + strconv.FormatInt(accountID, 10)
					held, err := primary.AcquirePooledAccount(ctx, accountID, poolID, request, 1)
					require.NoError(t, err)
					if held {
						require.NoError(t, primary.Release(ctx, slots.Resource{Kind: "account", ID: accountID}, request))
					}
					require.Equal(t, want, held)
				}
				probe := &regionalDownloadTransport{RoundTripper: client.Transport, tracked: tracked}
				probe.onClose = func(path string) {
					// Simulate an already persisted binding only in the isolated DB.
					// The production editor still forbids moving a live account.
					if tc.wantErr == nil && (path == media || path == last) {
						require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO upstream_pools(name,config)
VALUES ('download',jsonb_build_object('concurrency',1,'lines',jsonb_build_array(jsonb_build_object('account_id',$1::bigint)))) RETURNING id`, accountID).Scan(&poolID))
						t.Cleanup(func() {
							_, err := integrationDB.ExecContext(context.Background(), `DELETE FROM upstream_pools WHERE id=$1`, poolID)
							require.NoError(t, err)
						})
						_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET concurrency=1,
 extra=jsonb_build_object('upstream_pool_id',$2::bigint,'upstream_pool_concurrency',1) WHERE id=$1`, accountID, poolID)
						require.NoError(t, err)
						checkPool("during-download", false)
					}
					// Invalidate the creation route between two real HTTP calls.
					if (path == meta && tc.name == "revoked-after-metadata") || (path == first && tc.name == "revoked-after-match") {
						_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET credentials='{}' WHERE id=$1`, accountID)
						require.NoError(t, err)
					}
				}
				client.Transport = probe
				var provider service.BatchImageProvider
				if tc.vertex {
					provider = service.NewVertexBatchImageProvider(service.VertexBatchImageProviderOptions{BatchPredictionBaseURL: server.URL}, nil, service.NewVertexGCSObjectStore(server.URL, &client), regionalVertexTokens{})
				} else {
					provider = service.NewGeminiAPIBatchImageProvider(service.NewGeminiBatchHTTPClient(server.URL, &client))
				}
				batchID, err := service.NewBatchImageID()
				require.NoError(t, err)
				apiKeyID := int64(2001)
				repo := NewBatchImageRepository(integrationDB)
				_, err = repo.CreateBatchImageJob(ctx, service.CreateBatchImageJobParams{
					BatchID: batchID, UserID: 1001, APIKeyID: &apiKeyID, AccountID: &accountID,
					Provider: provider.Name(), Model: "image-test", Status: service.BatchImageJobStatusCompleted,
					ProviderOutputRef: &outputRef, RouteFingerprint: provider.RouteFingerprint(account), ItemCount: 1, SuccessCount: 1,
				})
				require.NoError(t, err)
				t.Cleanup(func() {
					_, cleanupErr := integrationDB.ExecContext(context.Background(), `DELETE FROM batch_image_jobs WHERE batch_id=$1`, batchID)
					require.NoError(t, cleanupErr)
				})
				_, err = repo.CreateBatchImageItem(ctx, service.CreateBatchImageItemParams{
					JobID: batchID, CustomID: "cover", Status: service.BatchImageItemStatusSuccess, ImageCount: 1,
				})
				require.NoError(t, err)

				concurrency := service.NewConcurrencyService(cache)
				defer concurrency.StopAPIKeyQueue()
				download := &service.BatchImageDownloadService{
					Repo: repo, ProviderRegistry: service.NewBatchImageProviderRegistry(provider),
					AccountResolver:    &service.BatchImageAccountRepositoryResolver{Repo: accounts},
					ConcurrencyService: concurrency,
					Limiter:            NewBatchImageDownloadLimiter(rdb, nil),
				}
				owner := service.BatchImageOwner{UserID: 1001, APIKeyID: apiKeyID}
				if kind == "item" {
					stream, err := download.OpenItemContent(ctx, owner, batchID, "cover", 0)
					if stream != nil {
						defer func() { require.NoError(t, stream.Reader.Close()) }()
					}
					require.ErrorIs(t, err, tc.wantErr)
					if tc.wantErr != nil {
						require.Nil(t, stream)
					} else {
						require.NotNil(t, stream)
						checkPermit(1)
						require.Zero(t, regionalBatchImageAuxiliaryRequestCount(t, accountID), "downstream reads no longer occupy the provider")
						checkPool("during-local-read", true)
						content, err := io.ReadAll(stream.Reader)
						require.NoError(t, err)
						require.Equal(t, []byte("first"), content)
					}
				} else {
					// This tiny ZIP fits the archive buffer until the final flush.
					var buf bytes.Buffer
					writeFailed := false
					w := regionalZipWriter(func(p []byte) (int, error) {
						tracked()
						require.Equal(t, tc.paths, probe.closed)
						if kind == "zip-write-failure" {
							writeFailed = true
							return 0, io.ErrClosedPipe
						}
						return buf.Write(p)
					})
					result, err := download.StreamZip(ctx, owner, batchID, service.BatchImageZipOptions{}, w)
					switch {
					case kind == "zip-write-failure":
						require.True(t, writeFailed)
						require.ErrorIs(t, err, service.ErrBatchImageDownloadFailed)
					case tc.wantErr != nil:
						require.ErrorIs(t, err, tc.wantErr)
						require.Zero(t, buf.Len(), "do not commit a partial archive")
					default:
						require.NoError(t, err)
						require.Equal(t, 1, result.FileCount)
						archive, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
						require.NoError(t, err)
						file, err := archive.Open("images/cover.png")
						require.NoError(t, err)
						content, err := io.ReadAll(file)
						require.NoError(t, file.Close())
						require.NoError(t, err)
						require.Equal(t, []byte("first"), content)
						require.Len(t, archive.File, 3)
					}
				}
				if tc.wantErr == nil && kind != "item" {
					checkPool("after-download", true)
				}
				require.Equal(t, tc.paths, probe.opened)
				require.Equal(t, tc.paths, probe.read)
				require.Equal(t, tc.paths, probe.closed)
				require.Zero(t, regionalBatchImageAuxiliaryRequestCount(t, accountID))
			})
		}
	}
}

func regionalBatchImageAuxiliaryRequestCount(t *testing.T, accountID int64) int {
	t.Helper()
	var count int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(), `
SELECT COUNT(*) FROM regional_unlimited_account_requests
WHERE account_id=$1 AND request_id LIKE $2`, accountID, service.AuxiliaryAccountRequestPrefix+"%").Scan(&count))
	return count
}

// Observe the actual client bodies synchronously, not the server goroutine.
type regionalDownloadTransport struct {
	http.RoundTripper
	tracked              func()
	onClose              func(string)
	opened, read, closed []string
}

func (p *regionalDownloadTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	p.tracked()
	path := r.URL.RequestURI()
	p.opened = append(p.opened, path)
	resp, err := p.RoundTripper.RoundTrip(r)
	if err == nil {
		resp.Body = &regionalDownloadBody{ReadCloser: resp.Body, probe: p, path: path}
	}
	return resp, err
}

type regionalDownloadBody struct {
	io.ReadCloser
	probe   *regionalDownloadTransport
	path    string
	started bool
}

func (b *regionalDownloadBody) Read(buf []byte) (int, error) {
	b.probe.tracked()
	if !b.started {
		b.started = true
		b.probe.read = append(b.probe.read, b.path)
	}
	return b.ReadCloser.Read(buf)
}

func (b *regionalDownloadBody) Close() error {
	b.probe.tracked()
	err := b.ReadCloser.Close()
	b.probe.closed = append(b.probe.closed, b.path)
	b.probe.onClose(b.path)
	return err
}

type regionalZipWriter func([]byte) (int, error)

func (w regionalZipWriter) Write(p []byte) (int, error) { return w(p) }

type regionalVertexTokens struct{ service.GeminiTokenCache }

func (regionalVertexTokens) GetAccessToken(context.Context, string) (string, error) {
	return "local", nil
}

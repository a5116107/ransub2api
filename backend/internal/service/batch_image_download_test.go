//go:build unit

package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestBatchImageDownloadService_DeadlineReachesProvider(t *testing.T) {
	for _, providerName := range []string{BatchImageProviderGeminiAPI, BatchImageProviderVertex} {
		for _, operation := range []string{"item", "zip"} {
			for _, stage := range []string{"metadata", "body"} {
				t.Run(providerName+"/"+operation+"/"+stage, func(t *testing.T) {
					requestDeadlines := make(chan time.Time, 4)
					server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						metadata := r.URL.Query().Get("alt") != "media" && !strings.HasSuffix(r.URL.Path, ":download")
						if metadata && stage == "body" {
							if providerName == BatchImageProviderGeminiAPI {
								_, _ = io.WriteString(w, `{}`)
							} else {
								_, _ = io.WriteString(w, `{"items":[{"name":"output/first.jsonl"}]}`)
							}
							return
						}
						if !metadata {
							_, _ = io.WriteString(w, `{"key":`)
							if err := http.NewResponseController(w).Flush(); err != nil {
								t.Errorf("flush stalled result fixture: %v", err)
								return
							}
						}
						<-r.Context().Done()
					}))
					defer server.Close()
					client := server.Client()
					client.Transport = &batchImageDownloadDeadlineTransport{base: client.Transport, deadlines: requestDeadlines}
					svc, repo, limiter := newTestBatchImageDownloadService()
					svc.Config.BatchImage.MaxDownloadDurationSeconds = 1
					account := testBatchImageAccount(101, AccountTypeAPIKey)
					var provider BatchImageProvider = NewGeminiAPIBatchImageProvider(NewGeminiBatchHTTPClient(server.URL, client))
					outputRef := "files/output"
					if providerName == BatchImageProviderVertex {
						account = *vertexServiceAccount()
						account.ID = 101
						provider = newTestVertexProvider(NewVertexBatchHTTPClient(server.URL, client), NewVertexGCSObjectStore(server.URL, client))
						outputRef = "gs://managed-bucket/output/"
					}
					job := repo.jobs["imgbatch_download"]
					job.Provider, job.ProviderOutputRef = providerName, &outputRef
					job.RouteFingerprint = provider.RouteFingerprint(&account)
					svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)
					svc.AccountResolver = &fakeBatchImageAccountResolver{account: &account}
					// The longer parent bounds the old implementation too, so a
					// missing download deadline fails without hanging the test.
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					started := time.Now()
					var err error
					if operation == "item" {
						_, err = svc.OpenItemContent(ctx, testBatchImageOwner(), job.BatchID, "cover/../001", 0)
					} else {
						_, err = svc.StreamZip(ctx, testBatchImageOwner(), job.BatchID, BatchImageZipOptions{}, io.Discard)
					}
					require.Error(t, err)
					require.Equal(t, 1, limiter.releaseCount)
					require.NoError(t, limiter.releaseContextErr, "download cancellation must not cancel permit cleanup")
					require.Nil(t, job.DownloadedAt)
					close(requestDeadlines)
					observed := 0
					for deadline := range requestDeadlines {
						observed++
						require.False(t, deadline.IsZero())
						require.LessOrEqual(t, deadline.Sub(started), 1500*time.Millisecond, "configured deadline must reach every physical provider request")
					}
					require.Positive(t, observed)
					require.NoError(t, ctx.Err(), "the download must stop before the longer parent expires")
				})
			}
		}
	}
}

type batchImageDownloadDeadlineTransport struct {
	base      http.RoundTripper
	deadlines chan<- time.Time
}

func (rt *batchImageDownloadDeadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	deadline, _ := req.Context().Deadline()
	rt.deadlines <- deadline
	return rt.base.RoundTrip(req)
}

func TestBatchImageDownloadService_ItemStreamCancellationAndRelease(t *testing.T) {
	for _, reason := range []string{"cancel", "deadline", "close"} {
		t.Run(reason, func(t *testing.T) {
			svc, _, _ := newTestBatchImageDownloadService()
			limiter := &batchImageDownloadLifecyclePermit{released: make(chan error, 2)}
			svc.Limiter = limiter
			ctx, cancel := context.WithCancel(context.Background())
			if reason == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
			}
			defer cancel()
			stream, err := svc.OpenItemContent(ctx, testBatchImageOwner(), "imgbatch_download", "cover/../001", 0)
			require.NoError(t, err)
			defer func() { require.NoError(t, stream.Reader.Close()) }()
			switch reason {
			case "cancel":
				cancel()
			case "close":
				require.NoError(t, stream.Reader.Close())
				require.NoError(t, ctx.Err(), "closing a returned stream must not cancel its caller")
			}
			select {
			case releaseErr := <-limiter.released:
				require.NoError(t, releaseErr, "cleanup must have its own live deadline")
			case <-time.After(time.Second):
				t.Fatal("item-stream cancellation did not release its permit")
			}
			_, err = stream.Reader.Read(make([]byte, 1))
			require.Error(t, err)
			require.NoError(t, stream.Reader.Close())
			select {
			case releaseErr := <-limiter.released:
				t.Fatalf("an already-released stream released again: %v", releaseErr)
			default:
			}
		})
	}

	t.Run("failed close remains retryable", func(t *testing.T) {
		svc, _, _ := newTestBatchImageDownloadService()
		limiter := &batchImageDownloadLifecyclePermit{released: make(chan error, 2)}
		limiter.fail.Store(true)
		svc.Limiter = limiter
		stream, err := svc.OpenItemContent(context.Background(), testBatchImageOwner(), "imgbatch_download", "cover/../001", 0)
		require.NoError(t, err)
		require.Error(t, stream.Reader.Close())
		require.NoError(t, <-limiter.released)
		require.NoError(t, stream.Reader.Close())
		require.NoError(t, <-limiter.released)
		require.NoError(t, stream.Reader.Close())
	})
}

type batchImageDownloadLifecyclePermit struct {
	released chan error
	fail     atomic.Bool
}

func (p *batchImageDownloadLifecyclePermit) Acquire(context.Context, string, string) (BatchImageDownloadPermit, error) {
	return p, nil
}

func (p *batchImageDownloadLifecyclePermit) Release(ctx context.Context) error {
	deadline, ok := ctx.Deadline()
	err := ctx.Err()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 3*time.Second {
		err = errors.New("permit cleanup deadline is missing or unbounded")
	}
	p.released <- err
	if p.fail.Swap(false) {
		return errors.New("injected permit release failure")
	}
	return nil
}

func TestBatchImageDownloadService_OpenItemContent(t *testing.T) {
	ctx := context.Background()

	t.Run("streams image bytes with safe headers data", func(t *testing.T) {
		svc, _, limiter := newTestBatchImageDownloadService()

		stream, err := svc.OpenItemContent(ctx, testBatchImageOwner(), "imgbatch_download", "cover/../001", 1)
		require.NoError(t, err)
		defer func() { require.NoError(t, stream.Reader.Close()) }()

		body, err := io.ReadAll(stream.Reader)
		require.NoError(t, err)
		require.Equal(t, []byte("second"), body)
		require.Equal(t, "image/jpeg", stream.ContentType)
		require.Equal(t, "cover___001.jpg", stream.Filename)
		require.Equal(t, 1, limiter.acquireCount)
		require.Zero(t, limiter.releaseCount)
		require.NoError(t, stream.Reader.Close())
		require.Equal(t, 1, limiter.releaseCount)
	})

	tests := []struct {
		name   string
		mutate func(*fakeBatchImageRepository)
		id     string
		item   string
		index  int
		want   error
	}{
		{name: "non_owner", id: "imgbatch_download", item: "cover/../001", mutate: func(r *fakeBatchImageRepository) {
			v := int64(999)
			r.jobs["imgbatch_download"].APIKeyID = &v
		}, want: ErrBatchImageJobNotFound},
		{name: "not_completed", id: "imgbatch_download", item: "cover/../001", mutate: func(r *fakeBatchImageRepository) {
			r.jobs["imgbatch_download"].Status = BatchImageJobStatusRunning
		}, want: ErrBatchImageNotReady},
		{name: "output_deleted", id: "imgbatch_download", item: "cover/../001", mutate: func(r *fakeBatchImageRepository) {
			r.jobs["imgbatch_download"].Status = BatchImageJobStatusOutputDeleted
		}, want: ErrBatchImageOutputDeleted},
		{name: "missing_item", id: "imgbatch_download", item: "missing", want: ErrBatchImageItemNotFound},
		{name: "failed_item", id: "imgbatch_download", item: "bad", want: ErrBatchImageItemFailed},
		{name: "out_of_range", id: "imgbatch_download", item: "cover/../001", index: 2, want: ErrBatchImageItemImageIndexOutOfRange},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, repo, _ := newTestBatchImageDownloadService()
			if tt.mutate != nil {
				tt.mutate(repo)
			}

			got, err := svc.OpenItemContent(ctx, testBatchImageOwner(), tt.id, tt.item, tt.index)
			require.Nil(t, got)
			require.ErrorIs(t, err, tt.want)
			require.NotContains(t, err.Error(), batchImageDownloadTestBase64)
			require.NotContains(t, err.Error(), "providers/")
			require.NotContains(t, err.Error(), "gs://")
		})
	}
}

func TestBatchImageDownloadService_AuxiliaryRequestCoversItemBody(t *testing.T) {
	cache := &auxiliaryRequestTestCache{}
	concurrency := NewConcurrencyService(cache)
	defer concurrency.StopAPIKeyQueue()

	closedWhileTracked := false
	body := &batchImageDownloadTrackingBody{
		Reader: strings.NewReader(batchImageDownloadResultJSONL()),
		onClose: func() error {
			closedWhileTracked = strings.HasPrefix(cache.active, AuxiliaryAccountRequestPrefix)
			return errors.New("cleanup-only body close error")
		},
	}
	provider := &batchImageDownloadTrackingProvider{
		publicBatchImageProvider: &publicBatchImageProvider{name: BatchImageProviderGeminiAPI},
		body:                     body,
	}
	svc, _, limiter := newTestBatchImageDownloadService()
	svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)
	svc.ConcurrencyService = concurrency

	stream, err := svc.OpenItemContent(context.Background(), testBatchImageOwner(), "imgbatch_download", "cover/../001", 0)
	require.NoError(t, err)
	content, err := io.ReadAll(stream.Reader)
	require.NoError(t, err)
	require.Equal(t, []byte("first"), content)
	require.True(t, closedWhileTracked, "the remote body must close before auxiliary ownership is released")
	require.Equal(t, 1, cache.claims)
	require.Equal(t, 1, cache.releases)
	require.Empty(t, cache.active)
	require.NoError(t, stream.Reader.Close())
	require.Equal(t, 1, limiter.releaseCount)
}

func TestBatchImageDownloadService_AuxiliaryRequestCoversZipBody(t *testing.T) {
	cache := &auxiliaryRequestTestCache{}
	concurrency := NewConcurrencyService(cache)
	defer concurrency.StopAPIKeyQueue()

	closedWhileTracked := false
	body := &batchImageDownloadTrackingBody{
		Reader: strings.NewReader(batchImageDownloadResultJSONL()),
		onClose: func() error {
			closedWhileTracked = strings.HasPrefix(cache.active, AuxiliaryAccountRequestPrefix)
			return errors.New("cleanup-only body close error")
		},
	}
	provider := &batchImageDownloadTrackingProvider{
		publicBatchImageProvider: &publicBatchImageProvider{name: BatchImageProviderGeminiAPI},
		body:                     body,
	}
	svc, _, limiter := newTestBatchImageDownloadService()
	svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)
	svc.ConcurrencyService = concurrency
	var output bytes.Buffer

	result, err := svc.StreamZip(context.Background(), testBatchImageOwner(), "imgbatch_download", BatchImageZipOptions{}, &output)
	require.NoError(t, err)
	require.Equal(t, 3, result.FileCount)
	require.True(t, closedWhileTracked, "the remote body must close before auxiliary ownership is released")
	require.Equal(t, 1, cache.claims)
	require.Equal(t, 1, cache.releases)
	require.Empty(t, cache.active)
	require.Equal(t, 1, limiter.releaseCount)
	readZipFiles(t, output.Bytes())
}

func TestBatchImageDownloadService_VertexLazyObjectReadStaysTracked(t *testing.T) {
	for _, operation := range []string{"item", "zip"} {
		t.Run(operation, func(t *testing.T) {
			cache := &auxiliaryRequestTestCache{}
			concurrency := NewConcurrencyService(cache)
			defer concurrency.StopAPIKeyQueue()

			outputRef := "gs://managed-bucket/batch-image/test/imgbatch_download/output/"
			firstObjectURI := outputRef + "predictions_1.jsonl"
			secondObjectURI := outputRef + "predictions_2.jsonl"
			store := &fakeVertexObjectStore{
				listed: []string{firstObjectURI, secondObjectURI},
				objects: map[string]string{
					firstObjectURI:  batchImageDownloadResultJSONL(),
					secondObjectURI: "{\"key\":\"unrelated\",\"response\":{\"candidates\":[]}}\n",
				},
			}
			openedObjects := 0
			allObjectsTracked := true
			store.onOpen = func(string) {
				openedObjects++
				allObjectsTracked = allObjectsTracked && strings.HasPrefix(cache.active, AuxiliaryAccountRequestPrefix)
			}
			provider := newTestVertexProvider(&fakeVertexBatchClient{}, store)
			account := vertexServiceAccount()
			account.ID = 101
			svc, repo, limiter := newTestBatchImageDownloadService()
			job := repo.jobs["imgbatch_download"]
			job.Provider = BatchImageProviderVertex
			job.ProviderOutputRef = &outputRef
			job.RouteFingerprint = provider.RouteFingerprint(account)
			svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)
			svc.AccountResolver = &fakeBatchImageAccountResolver{account: account}
			svc.ConcurrencyService = concurrency

			switch operation {
			case "item":
				stream, err := svc.OpenItemContent(context.Background(), testBatchImageOwner(), job.BatchID, "cover/../001", 0)
				require.NoError(t, err)
				content, err := io.ReadAll(stream.Reader)
				require.NoError(t, err)
				require.Equal(t, []byte("first"), content)
				require.NoError(t, stream.Reader.Close())
			case "zip":
				var output bytes.Buffer
				result, err := svc.StreamZip(context.Background(), testBatchImageOwner(), job.BatchID, BatchImageZipOptions{}, &output)
				require.NoError(t, err)
				require.Equal(t, 3, result.FileCount)
				readZipFiles(t, output.Bytes())
			}

			require.Equal(t, 2, openedObjects)
			require.True(t, allObjectsTracked, "lazy Vertex GCS reads must remain tracked across object boundaries")
			require.Equal(t, 1, cache.claims)
			require.Equal(t, 1, cache.releases)
			require.Empty(t, cache.active)
			require.Equal(t, 1, limiter.releaseCount)
		})
	}
}

func TestBatchImageDownloadService_ItemAuxiliaryRequestDenialStopsBeforeProvider(t *testing.T) {
	cache := &auxiliaryRequestTestCache{deny: true}
	concurrency := NewConcurrencyService(cache)
	defer concurrency.StopAPIKeyQueue()
	provider := &batchImageDownloadTrackingProvider{
		publicBatchImageProvider: &publicBatchImageProvider{name: BatchImageProviderGeminiAPI},
		body: &batchImageDownloadTrackingBody{
			Reader: strings.NewReader(batchImageDownloadResultJSONL()),
		},
	}
	svc, _, limiter := newTestBatchImageDownloadService()
	svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)
	svc.ConcurrencyService = concurrency

	stream, err := svc.OpenItemContent(context.Background(), testBatchImageOwner(), "imgbatch_download", "cover/../001", 0)
	require.Nil(t, stream)
	require.ErrorIs(t, err, ErrBatchImageRouteUnavailable)
	require.Zero(t, provider.openCalls)
	require.Equal(t, 1, cache.claims)
	require.Zero(t, cache.releases)
	require.Empty(t, cache.active)
	require.Equal(t, 1, limiter.releaseCount)
}

func TestBatchImageDownloadService_VertexLazyObjectOpenFailureReleasesAuxiliaryRequest(t *testing.T) {
	for _, operation := range []string{"item", "zip"} {
		t.Run(operation, func(t *testing.T) {
			cache := &auxiliaryRequestTestCache{}
			concurrency := NewConcurrencyService(cache)
			defer concurrency.StopAPIKeyQueue()

			outputRef := "gs://managed-bucket/batch-image/test/imgbatch_download/output/"
			store := &fakeVertexObjectStore{
				listed:  []string{outputRef + "predictions_1.jsonl"},
				openErr: errors.New("injected GCS object open failure"),
			}
			provider := newTestVertexProvider(&fakeVertexBatchClient{}, store)
			account := vertexServiceAccount()
			account.ID = 101
			svc, repo, limiter := newTestBatchImageDownloadService()
			job := repo.jobs["imgbatch_download"]
			job.Provider = BatchImageProviderVertex
			job.ProviderOutputRef = &outputRef
			job.RouteFingerprint = provider.RouteFingerprint(account)
			svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)
			svc.AccountResolver = &fakeBatchImageAccountResolver{account: account}
			svc.ConcurrencyService = concurrency

			switch operation {
			case "item":
				stream, err := svc.OpenItemContent(context.Background(), testBatchImageOwner(), job.BatchID, "cover/../001", 0)
				require.Nil(t, stream)
				require.ErrorIs(t, err, ErrBatchImageDownloadFailed)
			case "zip":
				var output bytes.Buffer
				result, err := svc.StreamZip(context.Background(), testBatchImageOwner(), job.BatchID, BatchImageZipOptions{}, &output)
				require.NotNil(t, result)
				require.Zero(t, result.FileCount)
				require.ErrorIs(t, err, ErrBatchImageDownloadFailed)
				require.Empty(t, output.Bytes())
			}

			require.Equal(t, 1, cache.claims)
			require.Equal(t, 1, cache.releases)
			require.Empty(t, cache.active)
			require.Equal(t, 1, limiter.releaseCount)
		})
	}
}

func TestBatchImageDownloadService_AuxiliaryRequestDenialStopsBeforeProvider(t *testing.T) {
	cache := &auxiliaryRequestTestCache{deny: true}
	concurrency := NewConcurrencyService(cache)
	defer concurrency.StopAPIKeyQueue()
	provider := &batchImageDownloadTrackingProvider{
		publicBatchImageProvider: &publicBatchImageProvider{name: BatchImageProviderGeminiAPI},
		body: &batchImageDownloadTrackingBody{
			Reader: strings.NewReader(batchImageDownloadResultJSONL()),
		},
	}
	svc, _, limiter := newTestBatchImageDownloadService()
	svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)
	svc.ConcurrencyService = concurrency
	var output bytes.Buffer

	result, err := svc.StreamZip(context.Background(), testBatchImageOwner(), "imgbatch_download", BatchImageZipOptions{}, &output)
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrBatchImageRouteUnavailable)
	require.Zero(t, provider.openCalls)
	require.Equal(t, 1, cache.claims)
	require.Zero(t, cache.releases)
	require.Empty(t, output.Bytes())
	require.Equal(t, 1, limiter.releaseCount)
}

func TestFindBatchImageLineImagesReadsPastMatchedLine(t *testing.T) {
	tailErr := errors.New("injected result tail read failure")
	reader := &batchImageDownloadTailErrorReader{
		data: []byte(batchImageDownloadResultJSONL() + "{\"key\":\"tail\",\"response\":{\"candidates\":[]}}\n"),
		err:  tailErr,
	}

	line, err := findBatchImageLineImages(reader, "cover/../001")
	require.Nil(t, line)
	require.ErrorIs(t, err, ErrBatchImageDownloadFailed)
	require.True(t, reader.tailRead, "a matched line must not short-circuit the result stream")
}

func TestBatchImageDownloadService_PreservesAdmissionErrorAfterMatchedItem(t *testing.T) {
	reader := &batchImageDownloadTailErrorReader{
		data: []byte(`{"key":"cover/../001","response":{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"Zmlyc3Q="}}]}}]}}` + "\n"),
		err:  ErrBatchImageRouteUnavailable,
	}
	provider := &batchImageDownloadTrackingProvider{
		publicBatchImageProvider: &publicBatchImageProvider{name: BatchImageProviderGeminiAPI},
		body:                     &batchImageDownloadTrackingBody{Reader: reader},
	}
	svc, _, _ := newTestBatchImageDownloadService()
	svc.ProviderRegistry = NewBatchImageProviderRegistry(provider)

	stream, err := svc.OpenItemContent(context.Background(), testBatchImageOwner(), "imgbatch_download", "cover/../001", 0)
	require.Nil(t, stream)
	require.ErrorIs(t, err, ErrBatchImageRouteUnavailable)
	require.True(t, reader.tailRead)
}

type batchImageDownloadTrackingBody struct {
	io.Reader
	onClose func() error
}

func (b *batchImageDownloadTrackingBody) Close() error {
	if b == nil || b.onClose == nil {
		return nil
	}
	return b.onClose()
}

type batchImageDownloadTrackingProvider struct {
	*publicBatchImageProvider
	body      io.ReadCloser
	openCalls int
}

func (p *batchImageDownloadTrackingProvider) OpenResult(context.Context, *BatchImageJob, *Account) (io.ReadCloser, string, error) {
	p.openCalls++
	return p.body, "application/jsonl", nil
}

type batchImageDownloadTailErrorReader struct {
	data     []byte
	offset   int
	err      error
	tailRead bool
}

func (r *batchImageDownloadTailErrorReader) Read(p []byte) (int, error) {
	if r.offset < len(r.data) {
		n := copy(p, r.data[r.offset:])
		r.offset += n
		return n, nil
	}
	r.tailRead = true
	return 0, r.err
}

func TestBatchImageDownloadService_StreamZip(t *testing.T) {
	ctx := context.Background()

	t.Run("streams zip with images manifest and errors", func(t *testing.T) {
		svc, _, limiter := newTestBatchImageDownloadService()
		var buf bytes.Buffer

		result, err := svc.StreamZip(ctx, testBatchImageOwner(), "imgbatch_download", BatchImageZipOptions{}, &buf)
		require.NoError(t, err)
		require.Equal(t, 3, result.FileCount)
		require.Equal(t, 1, limiter.acquireCount)
		require.Equal(t, 1, limiter.releaseCount)

		files := readZipFiles(t, buf.Bytes())
		require.Equal(t, []byte("first"), files["images/cover___001.png"])
		require.Equal(t, []byte("second"), files["images/cover___001_2.jpg"])
		require.Equal(t, []byte("third"), files["images/ok_2.webp"])
		require.Contains(t, files, "manifest.json")
		require.Contains(t, files, "errors.json")

		zipText := string(bytes.Join(mapValues(files), []byte("\n")))
		require.NotContains(t, zipText, batchImageDownloadTestBase64)
		require.NotContains(t, zipText, "provider_job_name")
		require.NotContains(t, zipText, "provider_input_ref")
		require.NotContains(t, zipText, "gcs_output_uri")
		require.NotContains(t, zipText, "account_id")
		require.NotContains(t, zipText, "providers/")
		require.NotContains(t, zipText, "gs://")

		var manifest struct {
			Files []struct {
				CustomID   string `json:"custom_id"`
				Filename   string `json:"filename"`
				MimeType   string `json:"mime_type"`
				ImageIndex int    `json:"image_index"`
			} `json:"files"`
		}
		require.NoError(t, json.Unmarshal(files["manifest.json"], &manifest))
		require.Len(t, manifest.Files, 3)
		require.Equal(t, "images/cover___001_2.jpg", manifest.Files[1].Filename)
		require.Equal(t, 1, manifest.Files[1].ImageIndex)

		var errorsJSON []map[string]string
		require.NoError(t, json.Unmarshal(files["errors.json"], &errorsJSON))
		require.Len(t, errorsJSON, 1)
		require.Equal(t, "bad", errorsJSON[0]["custom_id"])
		require.Equal(t, "SAFETY_BLOCKED", errorsJSON[0]["code"])
	})

	t.Run("limiter denial returns public limit error", func(t *testing.T) {
		svc, _, limiter := newTestBatchImageDownloadService()
		limiter.deny = true
		var buf bytes.Buffer

		result, err := svc.StreamZip(ctx, testBatchImageOwner(), "imgbatch_download", BatchImageZipOptions{}, &buf)
		require.Nil(t, result)
		require.ErrorIs(t, err, ErrBatchImageDownloadLimited)
		require.Empty(t, buf.Bytes())
	})

	t.Run("rejects too many zip items before opening output", func(t *testing.T) {
		svc, repo, _ := newTestBatchImageDownloadService()
		repo.jobs["imgbatch_download"].SuccessCount = 3
		svc.Config.BatchImage.MaxDownloadItemsZip = 1
		var buf bytes.Buffer

		result, err := svc.StreamZip(ctx, testBatchImageOwner(), "imgbatch_download", BatchImageZipOptions{}, &buf)
		require.Nil(t, result)
		require.ErrorIs(t, err, ErrBatchImageZipTooManyItems)
		require.Empty(t, buf.Bytes())
	})
}

func TestExtractBatchImagePartsFromResultLine(t *testing.T) {
	tests := []struct {
		name      string
		line      string
		wantID    string
		wantMime  string
		wantError string
	}{
		{name: "inlineData_mimeType_response", line: `{"key":"a","response":{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + batchImageDownloadTestBase64 + `"}}]}}]}}`, wantID: "a", wantMime: "image/png"},
		{name: "inline_data_mime_type_top_level", line: `{"custom_id":"b","candidates":[{"content":{"parts":[{"inline_data":{"mime_type":"image/jpeg","data":"` + batchImageDownloadTestBase64 + `"}}]}}]}`, wantID: "b", wantMime: "image/jpeg"},
		{name: "status_failure", line: `{"key":"c","status":{"code":"INVALID_ARGUMENT","message":"bad prompt"}}`, wantID: "c", wantError: "INVALID_ARGUMENT"},
		{name: "error_failure", line: `{"key":"d","error":{"code":"SAFETY","message":"blocked"}}`, wantID: "d", wantError: "SAFETY_BLOCKED"},
		{name: "empty_output", line: `{"key":"e","response":{"candidates":[{"content":{"parts":[{"text":"none"}]}}]}}`, wantID: "e", wantError: "EMPTY_IMAGE_OUTPUT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExtractBatchImagePartsFromResultLine([]byte(tt.line))
			require.NoError(t, err)
			require.Equal(t, tt.wantID, got.CustomID)
			if tt.wantMime != "" {
				require.Len(t, got.Images, 1)
				require.Equal(t, tt.wantMime, got.Images[0].MimeType)
				require.NotEmpty(t, got.Images[0].Base64Data)
			}
			if tt.wantError != "" {
				require.Equal(t, tt.wantError, got.ErrorCode)
			}
		})
	}

	_, err := ExtractBatchImagePartsFromResultLine([]byte(`{"response":{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + batchImageDownloadTestBase64 + `"}}]}}]}}`))
	require.Error(t, err)
	require.NotContains(t, err.Error(), batchImageDownloadTestBase64)
}

func TestBatchImageDownloadFilenames(t *testing.T) {
	require.Equal(t, "___secret_name.png", BatchImageSafeDownloadFilename("../../secret\nname", "png"))
	require.Equal(t, `attachment; filename="cover_001.png"`, BatchImageContentDispositionAttachment(`cover"001.png`))
}

func newTestBatchImageDownloadService() (*BatchImageDownloadService, *fakeBatchImageRepository, *fakeBatchImageDownloadLimiter) {
	repo := newFakeBatchImageRepository()
	apiKeyID := int64(22)
	accountID := int64(101)
	repo.jobs["imgbatch_download"] = &BatchImageJob{
		RouteFingerprint:  "batch-image-test-route",
		BatchID:           "imgbatch_download",
		UserID:            11,
		APIKeyID:          &apiKeyID,
		AccountID:         &accountID,
		Provider:          BatchImageProviderGeminiAPI,
		Model:             "gemini-2.5-flash-image",
		Status:            BatchImageJobStatusCompleted,
		ProviderJobName:   batchImageStringPtr("providers/internal/job"),
		ProviderOutputRef: batchImageStringPtr("gs://bucket/internal/output.jsonl"),
		ItemCount:         3,
		SuccessCount:      2,
		FailCount:         1,
		CreatedAt:         time.Now(),
	}
	mime := "image/png"
	ext := "png"
	webp := "image/webp"
	webpExt := "webp"
	code := "SAFETY_BLOCKED"
	msg := "blocked in gs://bucket/internal/output.jsonl"
	repo.items["imgbatch_download"] = []CreateBatchImageItemParams{
		{JobID: "imgbatch_download", CustomID: "cover/../001", Status: BatchImageItemStatusSuccess, MimeType: &mime, FileExtension: &ext, ImageCount: 2},
		{JobID: "imgbatch_download", CustomID: "bad", Status: BatchImageItemStatusFailed, ErrorCode: &code, ErrorMessage: &msg},
		{JobID: "imgbatch_download", CustomID: "ok_2", Status: BatchImageItemStatusSuccess, MimeType: &webp, FileExtension: &webpExt, ImageCount: 1},
	}
	provider := &publicBatchImageProvider{name: BatchImageProviderGeminiAPI, result: batchImageDownloadResultJSONL()}
	limiter := &fakeBatchImageDownloadLimiter{}
	svc := &BatchImageDownloadService{
		Repo:             repo,
		ProviderRegistry: NewBatchImageProviderRegistry(provider),
		AccountResolver:  &fakeBatchImageAccountResolver{account: &Account{ID: accountID, Platform: PlatformGemini, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}},
		Limiter:          limiter,
		Config:           &config.Config{BatchImage: config.BatchImageConfig{MaxDownloadItemsZip: 10, MaxDownloadDurationSeconds: 60}},
	}
	return svc, repo, limiter
}

const batchImageDownloadTestBase64 = "Zmlyc3Q="

func batchImageDownloadResultJSONL() string {
	return strings.Join([]string{
		`{"key":"cover/../001","response":{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"Zmlyc3Q="}},{"inlineData":{"mimeType":"image/jpeg","data":"c2Vjb25k"}}]}}]}}`,
		`{"key":"bad","error":{"code":"SAFETY","message":"blocked"}}`,
		`{"key":"ok_2","candidates":[{"content":{"parts":[{"inline_data":{"mime_type":"image/webp","data":"dGhpcmQ="}}]}}]}`,
	}, "\n") + "\n"
}

func readZipFiles(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	out := make(map[string][]byte, len(reader.File))
	for _, file := range reader.File {
		rc, err := file.Open()
		require.NoError(t, err)
		body, err := io.ReadAll(rc)
		require.NoError(t, err)
		require.NoError(t, rc.Close())
		out[file.Name] = body
	}
	return out
}

func mapValues(in map[string][]byte) [][]byte {
	out := make([][]byte, 0, len(in))
	for _, value := range in {
		out = append(out, value)
	}
	return out
}

type fakeBatchImageDownloadLimiter struct {
	acquireCount      int
	releaseCount      int
	deny              bool
	releaseContextErr error
}

func (l *fakeBatchImageDownloadLimiter) Acquire(context.Context, string, string) (BatchImageDownloadPermit, error) {
	l.acquireCount++
	if l.deny {
		return nil, ErrBatchImageDownloadLimited
	}
	return &fakeBatchImageDownloadPermit{release: func(ctx context.Context) {
		l.releaseCount++
		l.releaseContextErr = ctx.Err()
	}}, nil
}

type fakeBatchImageDownloadPermit struct {
	once    bool
	release func(context.Context)
}

func (p *fakeBatchImageDownloadPermit) Release(ctx context.Context) error {
	if p.once {
		return nil
	}
	p.once = true
	if p.release != nil {
		p.release(ctx)
	}
	return nil
}

var _ BatchImageDownloadLimiter = (*fakeBatchImageDownloadLimiter)(nil)
var _ BatchImageDownloadPermit = (*fakeBatchImageDownloadPermit)(nil)

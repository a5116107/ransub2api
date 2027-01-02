package repository

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	dbgroup "github.com/Wei-Shaw/sub2api/ent/group"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/regional/slots"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const procurementCatalogLockID int64 = 0x4250535052434154

func loadProcurementCatalog(ctx context.Context, db sqlQueryer) (*domain.ProcurementCatalog, error) {
	var raw string
	err := scanSingleRow(ctx, db, `SELECT value FROM settings WHERE key=$1`, []any{service.ProcurementCatalogSettingKey}, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return &domain.ProcurementCatalog{Version: 1, Buckets: []domain.ProcurementBucket{}}, nil
	}
	if err != nil {
		return nil, err
	}
	catalog, err := service.ParseProcurementCatalogCommand([]byte(raw))
	if err != nil || catalog.Validate() != nil {
		return nil, service.ErrProcurementCatalogUnavailable
	}
	return catalog.WithRevision(catalog.Revision), nil
}

func (r *channelRepository) ReadProcurementCatalog(ctx context.Context) (*domain.ProcurementCatalog, error) {
	return loadProcurementCatalog(ctx, r.db)
}

func (r *channelRepository) SaveProcurementCatalog(ctx context.Context, draft *domain.ProcurementCatalog) (*domain.ProcurementCatalog, error) {
	if draft.ValidateDraft() != nil || draft.Revision == domain.MaxProcurementPolicyRevision {
		return nil, service.ErrProcurementCatalogInvalid
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Serialize first creation as well as updates. Never hold this lock during
	// network calls, probes, or classification reads.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, procurementCatalogLockID); err != nil {
		return nil, err
	}
	current, err := loadProcurementCatalog(ctx, tx)
	if err != nil {
		return nil, err
	}
	if current.Revision != draft.Revision {
		return nil, service.ErrProcurementCatalogConflict
	}
	next := draft.WithRevision(draft.Revision + 1)
	raw, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO settings(key,value,updated_at) VALUES($1,$2,NOW())
 ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value,updated_at=EXCLUDED.updated_at`, service.ProcurementCatalogSettingKey, string(raw)); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return next, nil
}

func (r *channelRepository) PreviewProcurementClassification(ctx context.Context, command *service.ProcurementPreviewCommand, pricing ...service.ProcurementComponentPriceEvaluator) (*service.ProcurementClassificationPreview, error) {
	started := time.Now()
	if err := validateProcurementClassificationAccess(ctx, command, pricing); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := previewProcurementClassificationInTx(ctx, tx, command, started, true, nil, pricing...)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// Validate before opening SQL as well as for the transactional consumer.
func validateProcurementClassificationAccess(ctx context.Context, command *service.ProcurementPreviewCommand, pricing []service.ProcurementComponentPriceEvaluator) error {
	if len(pricing) > 1 || len(pricing) == 1 && pricing[0] == nil || command == nil || len(command.Requests) < 1 || len(command.Requests) > 100 || command.ProductGroupID != nil && (*command.ProductGroupID < 1 || *command.ProductGroupID > domain.MaxProcurementPolicyRevision) || command.PolicyDraft != nil && !command.EvaluateCandidate || command.ProfitDraft != nil && command.PolicyDraft == nil {
		return service.ErrProcurementCatalogInvalid
	}
	if command.SaleUserID != nil {
		if *command.SaleUserID < 1 || *command.SaleUserID > domain.MaxProcurementPolicyRevision || command.ProductGroupID == nil || len(pricing) != 1 {
			return service.ErrProcurementCatalogInvalid
		}
		if err := procurementManagementAccess(ctx, *command.ProductGroupID); err != nil {
			return err
		}
	}
	if command.SourceMapping != nil {
		if !command.ValidSourceSelection() {
			return service.ErrProcurementCatalogInvalid
		}
		if err := procurementSourceMappingAccess(ctx); err != nil {
			return err
		}
	}
	if command.EvaluateCandidate {
		if command.ProductGroupID == nil {
			return service.ErrProcurementCatalogInvalid
		}
		if err := procurementManagementAccess(ctx, *command.ProductGroupID); err != nil {
			return err
		}
	}
	for _, request := range command.Requests {
		if request.AccountID < 1 {
			return service.ErrProcurementCatalogInvalid
		}
	}
	return nil
}

// Both administrative preview and membership review consume this authority in
// their caller's snapshot; no nested transaction or saved eligibility store.
func previewProcurementClassificationInTx(ctx context.Context, tx *sql.Tx, command *service.ProcurementPreviewCommand, readStarted time.Time, includeObservations bool, prepared *service.Group, pricing ...service.ProcurementComponentPriceEvaluator) (*service.ProcurementClassificationPreview, error) {
	if err := validateProcurementClassificationAccess(ctx, command, pricing); err != nil {
		return nil, err
	}
	if command.ProductGroupID != nil && !command.EvaluateCandidate && procurementManagementAccess(ctx, *command.ProductGroupID) != nil {
		pricing = nil // Preserve scoped observers' original projection without procurement prices.
	}

	requests := command.Requests
	ids := make([]int64, 0, len(requests))
	for _, request := range requests {
		ids = append(ids, request.AccountID)
	}
	var err error
	var source *service.ProcurementSourceMapping
	if command.SourceMapping != nil {
		source, err = readProcurementSourceMappingInTx(ctx, tx, command.SourceMapping.ID)
		if err != nil {
			if errors.Is(err, service.ErrProcurementSourceMappingNotFound) {
				return nil, service.ErrProcurementSourceMappingConflict
			}
			return nil, err
		}
	}
	var catalog *domain.ProcurementCatalog
	if prepared != nil {
		if command.ProductGroupID == nil || prepared.ID != *command.ProductGroupID || command.PolicyDraft != nil || command.ProfitDraft != nil || command.SaleUserID != nil || prepared.ProcurementCatalog == nil {
			return nil, service.ErrProcurementCatalogInvalid
		}
		catalog = prepared.ProcurementCatalog
	} else {
		catalog, err = loadProcurementCatalog(ctx, tx)
		if err != nil {
			return nil, err
		}
	}
	// Reuse the original Account projection and group/proxy mapper in this
	// exact SQL snapshot; no second credential-bearing inventory is persisted.
	client := entClientForSQLTx(tx)
	var product *service.Group
	var draftPreview *service.ProcurementPolicyDraftPreview
	if command.ProductGroupID != nil {
		if prepared != nil {
			// The parent already read this product/catalog/source inventory in
			// this transaction. Reuse only those immutable inputs, never a gate
			// verdict, to avoid reloading the whole pool for every single scope.
			copy := *prepared
			product = &copy
		} else {
			entity, err := client.Group.Query().Where(dbgroup.IDEQ(*command.ProductGroupID), dbgroup.DeletedAtIsNil()).Only(ctx)
			if err != nil {
				return nil, err
			}
			product = groupEntityToService(entity)
		}
		if command.PolicyDraft != nil {
			raw, err := json.Marshal(command.PolicyDraft)
			if err != nil {
				return nil, service.ErrProcurementCatalogInvalid
			}
			prepared, _, err := service.PrepareProcurementPolicyUpdate(raw, product.ProcurementPolicy)
			if err != nil {
				return nil, err
			}
			draftPreview = &service.ProcurementPolicyDraftPreview{Version: 1, BasedOnRevision: command.PolicyDraft.Revision, OtherSettings: "saved_product", ProfitControlEnabled: product.ProfitControlEnabled, Policy: prepared.Clone()}
			product.ProcurementPolicy = prepared
			if command.ProfitDraft != nil {
				profit, err := command.ProfitDraft.Prepared()
				if err != nil || profit.Platform != product.Platform {
					return nil, service.ErrProcurementCatalogInvalid
				}
				draftPreview.Version, draftPreview.OtherSettings, draftPreview.ProfitDraft = 2, "saved_except_profit", profit
				draftPreview.ProfitControlEnabled = profit.ProfitControlEnabled
				product.RateMultiplier, product.ProfitControlEnabled = profit.RateMultiplier, profit.ProfitControlEnabled
				product.ProfitMinMargin, product.ProfitSafetyBuffer = profit.ProfitMinMargin, profit.ProfitSafetyBuffer
			}
		}
		if prepared == nil {
			product.ProcurementSources, _ = loadProcurementSources(ctx, tx, product)
		}
		if command.SaleUserID != nil {
			var active bool
			if err := tx.QueryRowContext(ctx, `SELECT status='active' FROM users WHERE id=$1 AND deleted_at IS NULL`, *command.SaleUserID).Scan(&active); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, service.ErrProcurementCatalogInvalid
				}
				return nil, err
			}
			if !active {
				return nil, service.ErrProcurementCatalogInvalid
			}
			rate, err := (&userGroupRateRepository{sql: tx}).GetByUserAndGroup(ctx, *command.SaleUserID, product.ID)
			if err != nil {
				return nil, err
			}
			if rate != nil {
				if math.IsNaN(*rate) || math.IsInf(*rate, 0) || *rate < 0 {
					return nil, service.ErrProcurementCatalogInvalid
				}
				product.RateMultiplier = *rate // This group exists only in the read-only SQL snapshot.
			}
		}
	}
	var priceChannel *service.Channel
	modelBilling := service.DefaultModelBillingConfig()
	if product != nil && len(pricing) == 1 {
		priceChannel = &service.Channel{}
		var mapping []byte
		err = tx.QueryRowContext(ctx, `SELECT c.id,c.status,c.billing_model_source,c.model_mapping FROM channels c
 JOIN channel_groups cg ON cg.channel_id=c.id WHERE cg.group_id=$1 AND c.status='active'`, product.ID).
			Scan(&priceChannel.ID, &priceChannel.Status, &priceChannel.BillingModelSource, &mapping)
		if errors.Is(err, sql.ErrNoRows) {
			priceChannel = nil
		} else if err != nil {
			return nil, err
		} else {
			priceChannel.GroupIDs = []int64{product.ID}
			if err = json.Unmarshal(mapping, &priceChannel.ModelMapping); err != nil {
				return nil, err
			}
			priceChannel.ModelPricing, err = listChannelModelPricing(ctx, tx, priceChannel.ID)
			if err != nil {
				return nil, err
			}
		}
		var raw sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT value::jsonb->'model_billing' FROM settings WHERE key=$1`, service.SettingKeyOAuthAutoConfig).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if raw.Valid && raw.String != "null" {
			if err = json.Unmarshal([]byte(raw.String), &modelBilling); err != nil {
				return nil, err
			}
		}
	}
	entities, err := observerAccountQuery(ctx, client.Account.Query()).Where(dbaccount.IDIn(ids...), dbaccount.DeletedAtIsNil()).All(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := newAccountRepositoryWithSQL(client, tx, nil).accountsToService(ctx, entities)
	if err != nil {
		return nil, err
	}
	// Include both native performance and AI-ops pauses in this same snapshot,
	// as the original final-turn admission reader does.
	paused, err := performancePaused(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*service.Account, len(accounts))
	for i := range accounts {
		accounts[i].PerformancePaused = paused[accounts[i].ID]
		byID[accounts[i].ID] = &accounts[i]
	}
	quality, err := readQualityScopesInTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	out := &service.ProcurementClassificationPreview{ProcurementCatalogSnapshot: service.ProcurementCatalogSnapshot{Catalog: catalog, Gaps: catalog.Gaps()}, Results: make([]service.ProcurementScopeClassification, 0, len(requests)), PolicyDraft: draftPreview}
	availability := make(map[int64][]*service.AvailabilityReport, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		prepared := account
		if account.HasManagedOpenAIConnections() && account.AuthConnectionID == "" {
			prepared = nil // Inventory cannot certify a connection not selected here.
		}
		availability[account.ID], err = readAvailabilityReportsInTx(ctx, tx, "account_id", account.ID, prepared)
		if err != nil {
			return nil, err
		}
	}
	behavior := make([]*scheduledTestResultRead, len(requests))
	if product != nil && product.ProcurementPolicy != nil && product.ProcurementPolicy.ModelBehavior == "answer_fingerprint" {
		for i, request := range requests {
			account := byID[request.AccountID]
			actual := request.Scope
			if account != nil {
				actual.Model = service.AvailabilityModelForAccount(account, request.PublicModel)
			}
			behavior[i], err = readMonitoringProbeScopeInTx(ctx, tx, account, actual, service.ModelTraceQuestionKind)
			if err != nil {
				return nil, err
			}
		}
	}
	cacheGates := make([]*scheduledTestResultRead, len(requests))
	if product != nil && product.ProcurementPolicy != nil && product.ProcurementPolicy.Cache != nil && product.ProcurementPolicy.Cache.Mode == "current_probe" {
		for i, request := range requests {
			account, actual := byID[request.AccountID], request.Scope
			if account != nil {
				actual.Model = service.AvailabilityModelForAccount(account, request.PublicModel)
			}
			cacheGates[i], err = readMonitoringProbeScopeInTx(ctx, tx, account, actual, service.UpstreamCacheQuestionKind)
			if err != nil {
				return nil, err
			}
		}
	}
	var tool, cache, fingerprint *scheduledTestResultRead
	if includeObservations && source != nil {
		if service.ProcurementToolCallScopeCovered(requests[0].Scope) {
			tool, err = readProcurementLatestScheduled(ctx, tx, requests[0], service.ToolCallQuestionKind)
			if err != nil {
				return nil, err
			}
		}
		cache, err = readProcurementLatestScheduled(ctx, tx, requests[0], service.UpstreamCacheQuestionKind)
		if err != nil {
			return nil, err
		}
		fingerprint, err = readProcurementLatestScheduled(ctx, tx, requests[0], service.ModelTraceQuestionKind)
		if err != nil {
			return nil, err
		}
	}
	var traffic *service.ProcurementSourceTrafficObservation
	var performance *service.ProcurementPerformanceObservation
	var reviewedPoolID int64
	if includeObservations && source != nil {
		var at time.Time
		if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
			return nil, err
		}
		if service.AssessProcurementSourceObservation(source, *command.SourceMapping, requests[0], at).State == "matching" {
			// Administrative source reads only. Saved membership reviews (including
			// automation) never consume this diagnostic, even for the same scope.
			if product != nil && product.ProfitControlEnabled && byID[requests[0].AccountID] != nil && service.ProcurementQualificationConfigured(product.ProcurementPolicy) {
				reviewedPoolID, err = readProcurementPoolMember(ctx, tx, requests[0].AccountID)
				if err != nil {
					return nil, err
				}
			}
			traffic = readProcurementSourceTraffic(ctx, tx, source, byID[requests[0].AccountID], requests[0].Scope, at)
			performance = readProcurementPerformance(ctx, tx, source, byID[requests[0].AccountID], requests[0], at)
		}
	}
	// Expiry is checked at the end of loading, not at transaction start.
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); err != nil {
		return nil, err
	}
	qualityRules := quality.assess(out.ObservedAt)
	for i, request := range requests {
		result := service.ClassifyProcurementScope(catalog, byID[request.AccountID], request, out.ObservedAt, product, command.EvaluateCandidate)
		if command.SourceMapping != nil {
			result.SourceObservation = service.AssessProcurementSourceObservation(source, *command.SourceMapping, request, out.ObservedAt)
		}
		if result.SourceObservation == nil || result.SourceObservation.State == "matching" {
			actual := request.Scope
			if product != nil && product.ProcurementPolicy != nil && product.ProcurementPolicy.ModelBehavior == "answer_fingerprint" && byID[request.AccountID] != nil {
				actual.Model = service.AvailabilityModelForAccount(byID[request.AccountID], request.PublicModel)
			}
			assess := service.AssessQualityScopeEvidence
			if product != nil && product.ProcurementPolicy != nil && product.ProcurementPolicy.ModelBehavior == "answer_fingerprint" {
				assess = service.AssessModelBehaviorQualityEvidence
			}
			result.Quality = assess(byID[request.AccountID], actual, qualityRules[request.AccountID], out.ObservedAt, quality.limited)
			if product != nil && product.ProcurementPolicy != nil && product.ProcurementPolicy.ModelBehavior == "answer_fingerprint" {
				var sample *service.ScheduledTestResult
				if behavior[i] != nil {
					sample = behavior[i].assess(out.ObservedAt)
				}
				result.Quality.ModelBehavior = service.AssessModelBehaviorScopeEvidence(byID[request.AccountID], actual, result.Quality, sample, out.ObservedAt)
			}
			result.Availability = service.AssessAvailabilityScopeEvidence(byID[request.AccountID], &actual, availability[request.AccountID], out.ObservedAt)
			if includeObservations && result.SourceObservation != nil {
				result.Traffic = traffic
				result.Performance = performance
				result.ModelTrace = &service.ProcurementModelTraceObservation{Version: 1, Status: "not_observed", ScopeStatus: "unknown"}
				if fingerprint != nil {
					sample := fingerprint.assess(out.ObservedAt)
					result.ModelTrace = &service.ProcurementModelTraceObservation{Version: 1, Status: "historical", ScopeStatus: service.ProcurementModelTraceScopeStatus(sample.PelicanConfig.ModelTraceResult, byID[request.AccountID], request),
						PlanID: sample.PlanID, ResultID: sample.ID, StartedAt: &sample.StartedAt, FinishedAt: &sample.FinishedAt, Run: sample.PelicanConfig.ModelTraceResult, Validity: sample.ModelTraceValidity}
				}
				result.CacheProbe = &service.ProcurementCacheProbeObservation{Version: 1, Status: "not_observed", ScopeStatus: "unknown"}
				if cache != nil {
					sample := cache.assess(out.ObservedAt)
					result.CacheProbe.Status = "invalid_record"
					if cfg := sample.PelicanConfig; cfg != nil && cfg.CacheProbeResult != nil && cfg.CacheProbeResult.AccountID == request.AccountID && cfg.CacheProbeResult.Settings.Model == request.PublicModel {
						result.CacheProbe = &service.ProcurementCacheProbeObservation{Version: 1, Status: "historical",
							ScopeStatus: service.ProcurementCacheProbeScopeStatus(cfg.CacheProbeResult, byID[request.AccountID], request),
							PlanID:      sample.PlanID, ResultID: sample.ID, StartedAt: &sample.StartedAt, FinishedAt: &sample.FinishedAt,
							Run: cfg.CacheProbeResult, Validity: sample.CacheProbeValidity}
					}
				}

				result.ToolCall = &service.ProcurementToolCallObservation{Version: 1, Status: "scope_not_covered"}
				if service.ProcurementToolCallScopeCovered(request.Scope) {
					result.ToolCall.Status = "not_observed"
					if tool != nil {
						sample := tool.assess(out.ObservedAt)
						result.ToolCall = &service.ProcurementToolCallObservation{Version: 1, Status: "historical", PlanID: sample.PlanID, ResultID: sample.ID,
							StartedAt: &sample.StartedAt, FinishedAt: &sample.FinishedAt, Probe: sample.PelicanConfig.ToolCallResult, Validity: sample.ToolCallValidity}
					}
				}
			}
		}
		if result.Product != nil {
			if command.SourceMapping != nil {
				result.Product.Version = 3
				result.Product.SourceObservation = result.SourceObservation
				result.Product.SourceApproval = service.AssessProcurementSourceGroupApproval(product, source)
			}
			if command.SaleUserID != nil {
				result.Product.PriceBasis, result.Product.SaleUserID = "user_group", command.SaleUserID
			}
			if len(pricing) == 1 {
				result.Product.ComponentPrice = pricing[0](ctx, service.ProcurementComponentPriceInput{
					Account: byID[request.AccountID], Request: request, Product: product, Channel: priceChannel, ModelBilling: modelBilling,
					ProductPreview: result.Product, EvaluatedAt: out.ObservedAt, ReadStarted: readStarted,
				})
			}
			var cacheEvidence *service.ProcurementCacheScopeEvidence
			if cacheGates[i] != nil && (result.SourceObservation == nil || result.SourceObservation.State == "matching") {
				account, actual := byID[request.AccountID], request.Scope
				if account != nil {
					actual.Model = service.AvailabilityModelForAccount(account, request.PublicModel)
				}
				cacheEvidence = service.AssessProcurementCacheScopeEvidence(account, actual, cacheGates[i].assess(out.ObservedAt), out.ObservedAt)
			}
			if reviewedPoolID > 0 && result.SourceObservation != nil && result.SourceObservation.State == "matching" {
				result.Product.AccountControls.ReviewPoolMember(byID[request.AccountID], reviewedPoolID)
			}
			result.Product.AssessEvidence(product.ProcurementPolicy, result.Quality, result.Availability, cacheEvidence, out.ObservedAt)
		}
		result.AssessQualification(command, product, byID[request.AccountID], out.ObservedAt)
		out.Results = append(out.Results, result)
	}
	return out, nil
}

// Reuse admission's exact numeric and document checks without taking a lock
// or reading seat usage. Missing/invalid membership retains the capacity veto.
func readProcurementPoolMember(ctx context.Context, tx *sql.Tx, id int64) (int64, error) {
	admission, err := scanAccountCapacity(tx.QueryRowContext(ctx, accountCapacitySQL, id))
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errRegionalPoolBinding) {
		return 0, nil
	}
	if err != nil || admission.PoolID == 0 {
		return 0, err
	}
	member, err := slots.AccountPoolMember(ctx, tx, id, admission)
	if err != nil || !member {
		return 0, err
	}
	return admission.PoolID, nil
}

// The same CTE supplies the original operations page. Only exact, private
// current-route selection and the public aggregate projection differ here.
func readProcurementSourceTraffic(ctx context.Context, tx *sql.Tx, source *service.ProcurementSourceMapping, account *service.Account, scope service.AvailabilityRequestScope, at time.Time) *service.ProcurementSourceTrafficObservation {
	out := &service.ProcurementSourceTrafficObservation{Version: 1, Status: "scope_not_covered", Source: "retained_physical_transport_attempts",
		SamplingBasis: "recorded_model_and_options", TrafficSource: "gateway_ingress", SupplierGroupStatus: "not_observed", ModelIdentity: "unknown",
		WindowFrom: at.Add(-24 * time.Hour).UTC(), WindowUntil: at.UTC()}
	expected := service.ProcurementSourceTrafficRequest(account, scope)
	fingerprint, known := service.AvailabilityPreparedRouteFingerprint(account)
	if expected == nil || !known {
		return out
	}
	out.Model, out.Transport, out.Status = expected.Model, "http", "query_failed"
	if scope.Protocol == "responses_ws_v2" {
		out.Transport = "ws_turn"
	}
	raw, err := json.Marshal(expected)
	if err != nil {
		return out
	}
	query := upstreamAttemptsCTEs + `, source_window AS (
 SELECT GREATEST($1::timestamptz,m.updated_at,g.updated_at,s.updated_at) AS since
 FROM procurement_supplier_group_accounts m JOIN procurement_supplier_groups g ON g.id=m.source_group_id
 JOIN procurement_supplier_sites s ON s.id=g.site_id WHERE m.id=$12
), matching AS (
 SELECT * FROM attributed WHERE identity_known AND raw_request_confirmed AND traffic_source='gateway_ingress'
 AND route_fingerprint=$9 AND credential_fingerprint=$10 AND request_scope=$11::jsonb
 AND started_at>=(SELECT since FROM source_window)
), stats AS (SELECT ` + upstreamAttemptsAggregate + `,` + upstreamAttemptCacheAggregate + ` raw_cache,
 ` + upstreamAttemptOutputAggregate + ` output,
 jsonb_build_object('version',1,'source',CASE $13 WHEN 'ws_turn' THEN 'canonical_physical_ws_turn_generation_start'
 ELSE 'canonical_physical_http_attempt' END,'first_byte',` + upstreamWaitAggregate("wait_first_byte") + `,
 'first_event',` + upstreamWaitAggregate("wait_first_event") + `,'first_reasoning',` + upstreamWaitAggregate("wait_first_reasoning") + `,
 'first_text',` + upstreamWaitAggregate("wait_first_text") + `) waits FROM matching)
 SELECT jsonb_build_object('window_from',(SELECT since FROM source_window),'stats',(SELECT to_jsonb(s) FROM stats s))`
	section := readUpstreamSection(ctx, tx, query, out.WindowFrom, out.WindowUntil, fmt.Sprintf(`[{"id":%d}]`, account.ID), "", account.ID, int64(0), "", "upstream",
		hex.EncodeToString(fingerprint[:]), config.UpstreamKeyFingerprint(account.GetCredential("api_key")), string(raw), source.ID, out.Transport)
	var data struct {
		From  time.Time       `json:"window_from"`
		Stats json.RawMessage `json:"stats"`
	}
	var count struct {
		Attempts int64 `json:"attempts"`
	}
	if section.Status != "ready" || json.Unmarshal(section.Data, &data) != nil || data.From.IsZero() ||
		data.From.Before(out.WindowFrom) || data.From.After(out.WindowUntil) || json.Unmarshal(data.Stats, &count) != nil || count.Attempts < 0 {
		return out
	}
	out.WindowFrom, out.Status = data.From, "no_samples"
	if count.Attempts > 0 {
		out.Status, out.Stats = "observed", data.Stats
	}
	return out
}

// Caller holds the same read-only snapshot as the product policy. A missing,
// disabled, foreign or self source invalidates the whole selected authority.
func loadProcurementSources(ctx context.Context, db sqlQueryer, product *service.Group) (*domain.ProcurementSourceSnapshot, error) {
	policy := product.ProcurementPolicy
	if policy == nil || policy.Version < 6 || policy.SourceGroupIDs == nil {
		return nil, nil
	}
	if policy.Validate() != nil {
		return nil, service.ErrProcurementPolicyInvalid
	}
	groups := policy.SourceGroupIDs
	out := &domain.ProcurementSourceSnapshot{Version: 1, ProductGroupID: product.ID, PolicyRevision: policy.Revision, GroupIDs: append([]int64{}, groups...), AccountIDs: []int64{}, AccountSourceGroups: map[int64][]int64{}}
	if len(groups) == 0 {
		if err := out.ValidateFor(product.ID, policy); err != nil {
			return nil, err
		}
		return out, nil
	}
	var count int
	if err := scanSingleRow(ctx, db, `SELECT count(*) FROM groups WHERE id=ANY($1) AND id<>$2 AND deleted_at IS NULL AND status='active' AND platform=$3`, []any{pq.Array(groups), product.ID, product.Platform}, &count); err != nil {
		return nil, err
	}
	if count != len(groups) {
		return nil, service.ErrProcurementPolicyInvalid
	}
	// Bound by distinct accounts, not membership rows: a single account may
	// be in every approved group. The extra ID makes ValidateFor reject an
	// oversized snapshot, never silently authorize a prefix of the pool.
	const members = ` FROM account_groups ag JOIN accounts a ON a.id=ag.account_id WHERE ag.group_id=ANY($1) AND a.deleted_at IS NULL AND a.platform=$2`
	const byAccount = ` ORDER BY a.id LIMIT 10001`
	query := `SELECT DISTINCT a.id` + members + byAccount
	if len(groups) > 1 {
		query = `SELECT a.id,array_agg(DISTINCT ag.group_id ORDER BY ag.group_id)` + members + ` GROUP BY a.id` + byAccount
	}
	rows, err := db.QueryContext(ctx, query, pq.Array(groups), product.Platform)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var sources []int64
		if len(groups) == 1 {
			err = rows.Scan(&id)
			sources = []int64{groups[0]}
		} else {
			err = rows.Scan(&id, pq.Array(&sources))
		}
		if err != nil {
			return nil, err
		}
		out.AccountIDs = append(out.AccountIDs, id)
		out.AccountSourceGroups[id] = sources
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := out.ValidateFor(product.ID, policy); err != nil {
		return nil, err
	}
	return out, nil
}

// Share the existing detail reader and its private route checks. Latest means
// latest attempt, including failure/deferment, not the most recent green sample.
func readProcurementLatestScheduled(ctx context.Context, tx *sql.Tx, request service.ProfitPreviewRequestScope, kind string) (*scheduledTestResultRead, error) {
	var planID, resultID int64
	nativeMessages := request.Scope.Protocol == "messages_http" && (kind == service.UpstreamCacheQuestionKind || kind == service.ModelTraceQuestionKind)
	path := []string{"messages_speed"}
	if kind == service.UpstreamCacheQuestionKind {
		path = []string{"cache_probe", "speed"}
	}
	capability := request.Scope.Capability
	err := tx.QueryRowContext(ctx, `SELECT p.id,r.id FROM scheduled_test_plans p
 JOIN scheduled_test_results r ON r.plan_id=p.id
 WHERE p.account_id=$1 AND r.pelican_config->>'question_kind'=$2 AND r.pelican_config->>'model_id'=$3
 AND `+monitoringProbeResultSpeedPredicate+`
 AND `+monitoringProbeResultCapabilityPredicate+`
 ORDER BY r.started_at DESC,r.id DESC LIMIT 1`, request.AccountID, kind, request.PublicModel, nativeMessages, request.Scope.Speed, pq.Array(path), kind == service.UpstreamCacheQuestionKind, capability).Scan(&planID, &resultID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return readScheduledTestResultInTx(ctx, tx, planID, resultID)
}

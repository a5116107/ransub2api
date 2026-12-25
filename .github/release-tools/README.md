# Release matrix

The release workflow builds the frontend once, then runs each configured Go target on its own Linux runner. `CGO_ENABLED=0` permits cross-compilation. The target matrix is read from `.goreleaser.yaml`, including its exclusions; simple releases select Linux amd64 only.

Each build uses GoReleaser OSS in snapshot mode with the selected release version and one target. Archive naming, bundled files, Go flags and release templates remain in the existing GoReleaser configurations. Every archive is accompanied by its source commit, target, version and SHA256. The publishing job verifies the complete matrix before building images or publishing. It uses GoReleaser's `extra_files` support to publish existing archives and checksums, with builds disabled. No Pro license is needed.

Go caches are isolated by target and refreshed on each source commit, with fallback to the preceding target cache. Save uses the original restore key, even if a build hook changes `go.sum`. Matrix jobs upload uniquely named artifacts. The publishing job extracts only the regular Linux binary from each verified archive and restores its executable permission before constructing Docker contexts. QEMU remains limited to runtime-image instructions. DockerHub images are omitted when its credentials are absent; GHCR is always retained. Simple mode still publishes only the amd64 GHCR image and the simple release description.

All build jobs use the commit resolved by `prepare`, including a manual release's selected tag. Helper scripts come from the workflow revision and are passed as a run-local artifact, so older application tags do not need to contain the new scripts. The workflow serializes release runs to prevent simultaneous updates to moving image tags.

Manual tag builds require the tagged commit's `backend/cmd/server/VERSION` to match the tag. Only an explicit manual recovery may set `allow_version_mismatch=true` (`plan --allow-version-mismatch`) to embed a retained older tag's version. Releases do not rewrite VERSION on the default branch after publication. The existing automatic custom channel continues embedding its selected revision through `main.Version` and recording that exact version and source commit in the checked release manifest; rebuilding that source manually must select the same version explicitly.

Linux archives require all six regular, nonempty `deploy/lb-controller` worker scripts for custom releases newer than `2.25.5-ransub.9` and standard releases from `2.29.5`. Custom revisions are compared numerically even when the committed VERSION still uses an older upstream base. Collection, verification, image preparation and local publication enforce this rule, including duplicate, linked and oversized-file rejection. Earlier archives, including `2.25.5-ransub.9`, remain accepted for rollback. Worker release metadata and migration catalogs come exclusively from `a5116107/ransub2api`, using its `ransub2api-<commit>` source archive root. Stable `X.Y.Z` and `X.Y.Z-ransub.N` versions compare numerically; worker/schema downgrades remain blocked. Enrollment reuses root-approved site inventories or an explicit `SUB2API_LB_SITE`; it does not create a new site or enable mixed-version traffic.

For custom stable releases newer than `2.25.5-ransub.9`, keep the selected Git commit available during collection and verification. Every target must carry a single regular, nonempty `deploy/check-v2255-rollback.sql`, `THIRD_PARTY_NOTICES.md` and `LICENSES/BEpusdt-GPL-3.0.txt` matching that commit (LF/CRLF accepted). Image preparation copies both licensing files from the verified archive, not a possibly different checkout. A recomputed archive checksum is not a substitute. Rebuild a rejected candidate from the correct commit; leave published rollback packages intact. Run the **new** rollback check before starting a legacy binary.

The matching server provides `-check-migrations` for read-only schema/history checks and `-migrate-only` to apply pending migrations and exit. These commands read the existing `CONFIG_FILE`/`DATA_DIR` and `DATABASE_*` settings without starting HTTP, Redis, background workers or administrator/JWT seeders. `database.migration_mode=validate` (or `DATABASE_MIGRATION_MODE=validate`) prevents followers from applying migrations or entering setup on normal startup; run the explicit migration command once before starting them. This setting constrains schema migration, not all application writes. Keep the published migration SQL and verify full application rollback separately; a schema check alone does not establish billing-queue or mixed-version compatibility.

## Validate without publication

From a branch containing this workflow:

```bash
gh workflow run release.yml --ref <branch> \
  -f tag=<branch> -f dry_run=true -f simple_release=false
```

A dry run builds all selected archives and both runtime images, verifies artifact provenance and produces the final checksum file. It exports images locally as OCI archives instead of pushing them. It skips registry logins, GitHub Release publication, DockerHub description updates and Telegram notifications. Test the simple path separately with `simple_release=true`.

Dry-run artifacts are available in the Actions run, including `release-dry-run-report`. Compare job start/end times, GoReleaser's build duration and cache restore results. Do not present an initial cold-cache run as a warmed-cache benchmark; publishing network time is not measured by dry runs.

Run the helper checks locally using Python and Bash 4+. On Windows the shell fixtures use Git Bash from Git for Windows. Image tests record Docker arguments locally. The installer tests use a disposable directory and local archive fixtures. Linux checks the on-disk executable bits. Windows checks the requested file mode.

```bash
python -m pip install -r .github/release-tools/requirements-release.txt
python -B -m unittest discover -s .github/release-tools
bash -n .github/release-tools/release-images.sh
```


## Production verification boundaries

Production smoke checks send only valid, bounded positive business requests. Run malformed input, orphan tool output, injected upstream failures and other expected-error cases in local tests or disposable isolated rehearsals, not against the production URL with a real user's key. An expected rejection still creates a real production error record and can mislead operators.

Identify operator HTTP probes with `RanSub2API-Production-Smoke/1.0` (tool round trips keep their existing tool-verification identity). Preserve returned gateway/client request IDs and the probe ID in sanitized results; never store keys or conversation bodies. A failed positive probe stays failed and is investigated before another paid invocation. Do not hide errors by User-Agent, loosen request validation or delete historical error records to make a smoke check appear clean.

## Automatic custom stable channel without test CI

The user-owned public channel is `a5116107/ransub2api`. Its `production` branch retains custom history. `sync-upstream.yml` tracks stable `ranxi2001/sub2api` releases every six hours. `upstream/stable` mirrors the pinned application sources with the owner's `.github/workflows` directory retained. Each tracking commit includes the raw upstream commit as a parent and in `Upstream-Commit`; all non-workflow files must match it exactly. This avoids requiring workflow-write credentials in Actions or importing upstream CI. Never use this tracking branch as a production artifact. The unrelated `a5116107/bps2api` fork is unchanged.

A one-time local `python -B .github/release-tools/sync_upstream.py --bootstrap-tracking` transitions an existing raw tracking branch to the owner workflow policy. It uses existing owner credentials, a normal fast-forward push and a `[skip ci]` commit, without storing a long-lived token in GitHub. Subsequent scheduled pushes use the ephemeral `github.token`; the script verifies unchanged workflow files before pushing. Upstream history rewrites stop synchronization. Git failures show sanitized stderr.

The helper preserves an unmerged `integration/upstream-stable` candidate. When it lacks the tracking commit, the generated title stays version-neutral and the review snapshot marks `requires_integration`. Reviewers should check the listed candidate SHA and any individually ported changes. Only the tracking branch mirrors upstream application files. The helper updates the marked section of the description and its own titles, preserves manual notes, and leaves the tracking PR open until the review branch includes the tracked commit. The scheduled job runs the helper from `production`. If that candidate is already merged, the next release is proposed from the new tracking tip instead of creating an empty PR from the old candidate. Review semantic conflicts and run local regression, migration and rollback checks before promotion. Scheduled upstream synchronization does not merge, compile, publish or deploy. Imported test workflows retain manual triggers.

After accepted application changes reach the owner's `production` branch, `release.yml` automatically selects the next `X.Y.Z-ransub.N`, builds the embedded frontend and Linux amd64 archive, verifies checksums/source identity and the packaged executable, publishes its GHCR revision image, then publishes the public stable Release and promotes the image's `latest` tag. The frontend is type-checked and built directly; the package's test-containing build alias and all test CI are excluded. Feature/tracking branches and pushed tags do not trigger production publication. This does not merge upstream code, deploy, restart services or send announcements.

A 15-minute scheduled check recovers skipped push events (including `[skip ci]` and bot pushes). GitHub schedules can be delayed. It reads `production`, compares application sources with the latest published custom tag, and does nothing for already-published, documentation/tooling-only or backend Go-test-only (`*_test.go`) changes. Runtime source, embedded data, migrations, resources and dependencies still count as application changes, including when changed alongside tests. Versions come from the committed VERSION base plus the next available custom revision. Only a higher unpublished revision already pointing to the same source can be reused. Automatic promotion rejects downgrades, unrelated histories and stale production builds. Concurrent release runs are serialized. Partial draft uploads may be repaired only for the same unpublished source/tag; published release assets remain immutable. If production advances during upload, the draft stays unpublished and its image does not become `latest`.

The same check compares the stable revision image with `latest` and repairs a missing/stale image pointer without rebuilding or issuing another Release. This recovers an interrupted image promotion after Release publication; matching images are left unchanged.

The online admin updater continues reading this repository's public latest Release. It caches update checks for 20 minutes; **Check for updates** forces a fresh check. Installation and service restart retain the existing explicit one-click controls. A successful Release is distinct from a verified production installation. Keep migration/rollback checks local before promoting application code.

Manual local publication remains available for recovery. Build from committed clean source, then publish its exact tag and archives:

```powershell
python .github/release-tools/release_matrix.py local-build --simple --output H:/Root/DevCache/releases/ransub2api
git tag -a vX.Y.Z-ransub.N -m "Custom stable release"
git push origin vX.Y.Z-ransub.N
python .github/release-tools/release_matrix.py local-publish --input H:/Root/DevCache/releases/ransub2api --notes NOTES_PATH
```

`--simple` builds a real Linux amd64 archive including the embedded frontend; it is not the old image-only simple release. Other targets remain unavailable until built and verified. Publication first creates a draft and compares GitHub-calculated asset digests before making it latest. Failures leave the draft unpublished. No GitHub credential is included in the package or required by public update downloads.

Local builds select the tracked `vite.config.ts` explicitly and write frontend assets into one fresh, task-owned directory under the release output. The existing Go build uses an `-overlay` mapping to embed only those assets while hiding historical development `backend/internal/web/dist` files; it does not delete or modify that development directory. The fresh assets and overlay are reclaimed after the build, including compiler failures. Do not work around a protected output directory by embedding its accumulated resources.

`verify`, image contexts and publication enforce the online updater's unchanged 500 MiB archive and extracted-binary limits. An oversized, empty, missing, duplicate or linked executable is rejected even when its checksum and source manifest match. Keep the runtime decompression bound; investigate stale embedded inputs instead of raising it to publish an inflated build.

To recover a missing GHCR runtime image for a locally published release, manually dispatch the existing Release workflow with `tag=vX.Y.Z-ransub.N` and `prebuilt_only=true`. This path verifies the downloaded archive against its source commit and packages it without compiling or running test CI. Confirm public image pull access before pinning production to its digest. Container update binaries must persist across recreation; keep the previous image and database/data backups until deployment acceptance is complete.

## Local upgrade, rollback and shared-state rehearsal

For release acceptance, use the **directory** produced by `local-build --simple`,
not a separately compiled binary. The following example uses a retained `.9`
baseline and a candidate that includes the rollback SQL, migrations and features
exercised below. Set the candidate directory, full 40-character source SHA and
new evidence paths for your run. Run from a checkout containing both commits.

```powershell
$standard = 'H:/Root/DevCache/evidence/upgrade-standard.json'
$mixed = 'H:/Root/DevCache/evidence/upgrade-mixed.json'
$common = @(
  '--baseline', 'H:/Root/DevCache/releases/ransub2api/2.25.5-ransub.9',
  '--candidate', 'CANDIDATE_BUILD_DIRECTORY', '--candidate-sha', 'CANDIDATE_SHA',
  '--scratch', 'H:/Root/DevCache/scratch/sub2api-verify',
  '--postgres-image', 'postgres:18.1-alpine3.23', '--redis-image', 'redis:8.4-alpine',
  '--overlap-config', '--overlap-requests', '--l1-peer', 'candidate',
  '--announcement-rollback', '--admin-restart', '--app-rollback', '--video-recovery',
  '--snapshot-until', '2026-12-14T12:46:19Z'
)
python -B .github/release-tools/release_matrix.py local-rehearse @common --output $standard
if ($LASTEXITCODE) { throw 'Inspect the standard rehearsal before continuing' }
python -B .github/release-tools/release_matrix.py local-rehearse @common --output $mixed --mixed-v2255-history $standard
if ($LASTEXITCODE) { throw 'Inspect the mixed rehearsal' }
```

The CLI verifies both archives and their manifests, the candidate's `checksums.txt`
and the rollback SQL against the selected source. Each tar must contain one
regular root `sub2api` and no other updater-selectable executable. Each program's
`-version` must match its manifest version and commit. The candidate executable
and rollback check come from the same verified archive. The report records both
archive and executable hashes, the LF-normalized `rollback_sql_sha256` and the
loaded executable digest at each start.

To **also** check `.16`, run this separate standard rehearsal. Leave `$common`
and the two `.9` reports above unchanged. Never pass the `.16` result to
`--mixed-v2255-history`.

```powershell
$previous = $common.Clone()
$previous[$previous.IndexOf('--baseline') + 1] = 'H:/Root/DevCache/releases/ransub2api/2.25.5-ransub.16'
$previousReport = 'H:/Root/DevCache/evidence/upgrade-from-16-standard.json'
python -B .github/release-tools/release_matrix.py local-rehearse @previous --output $previousReport
if ($LASTEXITCODE) { throw 'Inspect the .16 standard rehearsal' }
```

The owner's published Linux amd64 archives `2.25.5-ransub.10` through `.16`
predate the worker and rollback bundle. Only a **release-bundle rehearsal
baseline** may use those exact archives:
version, commit, release target, checksum file and archive SHA-256 must match
the pinned publication. This does not apply to rebuilt archives, candidates,
standalone development runs, `verify`, collection, image preparation or publication.
The candidate still supplies the verified rollback SQL. Mixed history is
limited to the two [observed baselines](#optional-mixed-migration-history).

For development only, `--candidate` also accepts a standalone Linux amd64
binary. This mode uses the checkout's rollback SQL and verifies the commits,
not a candidate release bundle. Do not use its result for release acceptance.

Keep scratch and evidence outside **both** release directories. Use a new result
file in an existing directory. Existing output files (including links) and
reserved scratch binary paths are rejected. Startup and Docker diagnostics redact
known fixture credentials before truncation. A Docker cleanup failure fails the
run and retains extracted files for recovery. A replaced or modified scratch
binary is retained and reported as a cleanup failure.

If Docker creation times out or returns an invalid ID, the run still fails. Cleanup uses the pending name only for inspection. Both the candidate SHA and the unique run label must match before removal by full ID. A missing or inconclusive lookup after a lost receipt leaves `removed=false` and the pending name in the report: check for late creation before retrying. Never delete by name alone, even for a repeat run of the same commit.

Resolve the active Docker context before inspecting images. An explicit `DOCKER_CONTEXT` takes precedence over `DOCKER_HOST`; otherwise an explicit host overrides the saved context. Only an absolute local Unix socket or local Windows named pipe is accepted. Pin this endpoint for every operation through cleanup, even if the selected context later changes. The two network-disabled `-version` probes are tracked containers too: check the exit status before reading their output and include both in cleanup, including on timeout. A failed probe stops before the database or fixture network is created.

The candidate must be Linux amd64 with exactly one complete source SHA in the `-version` commit field. The baseline manifest/archive hash and both binary identities are checked before creating the fixture. The command requires a local Docker daemon and already available `python:3.11-slim`, `postgres:17-alpine` and `redis:7-alpine` images; it never pulls images or accesses production. Override the image options only with compatible locally installed images. The runtime image needs Python 3.11 or later for the standard-library loopback HTTP client and `/proc/1/exe` digest check.

An internal Docker network and tmpfs-backed data isolate the fixture; no port is published. Synthetic admin/account data completes normal fixture onboarding, without changing the production guard or user acknowledgements. Stages are baseline → stopped baseline → candidate → stopped candidate → old binary rollback → stopped rollback → candidate again. Each stage verifies the actual running binary hash, health and authenticated API access. Checks cover unchanged old migration checksums, account credentials/pricing and paused performance-monitor state, a legacy-shaped save retaining the candidate's TPS target, an ordinary account edit after rollback, and idempotent re-upgrade.

When the upgrade introduces `416_company_teams.sql`, the rehearsal creates a team,
deposits 2.00000001, creates and rotates a team Key and checks its separation from
personal Keys. The [read-only rollback check](../../deploy/check-v2255-rollback.sql)
must still report `team_keys` after disabling the Key and the feature. Only the
fixture's own disposable Key is soft-deleted. The check must return `[]` after
shutdown. The check reports `app_keys` for every non-deleted `app:` record,
including disabled ones. Retire managed bindings on a compatible version,
retain the binding history for late usage and investigate any unbound records.
`gemini_cache_mutations` blocks rollback for pending cache updates or deletes,
even after lease expiry. Drain them on the compatible version before stopping
workers. Run the check again with writes stopped.
For candidates with the custom 429 migration, the stopped-writer rehearsal
checks a synthetic PATCH and a stale DELETE before and after cache expiry.
Only the isolated fixture is retired, and only with its expected token.
The rehearsal then checks that `personal_leases` blocks legacy, active,
review and both zero and positive bounded reservations. With PostgreSQL
clear, it separately exercises the wallet and quota indexes, their amount
records and the transfer lock in the disposable Redis DB 0. Any remaining
key or inconclusive check stops the rollback. The standard and mixed results
must each contain the cache and funding checks (`gemini_cache_rollback`,
`funding_rollback`); a previous pass without them is insufficient. These are
local interlocks, not proof of supplier recovery, a live admin downgrade or
production writer isolation. Follow the [drained rollback procedure](../../docs/api-key-multi-group.md#升级与旧版回退)
for the actual primary, Redis databases and workers; never remove business
records to obtain an empty check.
For candidates with application consent enabled, add `--app-rollback` to
`--overlap-requests`. This uses a group that has already served the fixture's
text model. The historical bill alone supplies no proof of availability.
The rehearsal creates an application, approves consent and exchanges its code
using S256. It checks the owner and group, expects `401 invalid_token` after
revocation, and requires `app_keys` to block rollback with the Key active and
again after disabling it in the disposable database. Deleting the fixture
application through the management API retires its binding. The same retired
binding must survive legacy writes and re-upgrade. The old access token must
then return `403 app_disabled`. `app_rollback` records only the outcomes.

A `video_precharges` result blocks rollback until every intent is
`settled` or `refunded`, has `final_at` set and has cleared `cache_dirty`.
Reconcile through the original service and retain the financial records.
When the candidate adds migration 423, the rehearsal stops the candidate
and inserts two synthetic records into the disposable database. It verifies
that review, a missing final timestamp and a pending cache acknowledgement
each prevent rollback. After the check clears, the original settled and
refunded records must match exactly after legacy writes and re-upgrade.
`video_rollback` covers record preservation only. No media request is sent.

For candidates with the precharge worker, run `local-rehearse` with
`--video-recovery --l1-peer candidate`. The original worker claims an expired,
unsent reservation while its synthetic subscription is absent. After that
container stops, the two replacement containers share the database and Redis.
The rehearsal restores the subscription and expires only the fixture's lease.
`video_recovery` requires one refund against the original weekly and monthly
windows, an unchanged new daily window, a terminal cache acknowledgement and
unchanged usage, claim and quote counts. This runs on a single Docker host
without posting or polling a media job.

Rollback and re-upgrade must preserve the personal Key edit, the exact
combined wallet balance after verified usage charges, one deposit ledger entry
and the deleted Key's state.
Replaying the deposit must return the original transaction. See `team_rollback`,
`rollback_blockers` and the [operator procedure](../../docs/api-key-multi-group.md#升级与旧版回退).

After the serial stages, both binaries run concurrently against the same PostgreSQL and Redis. A non-exclusive standard group and an assigned synthetic API Key exercise the normal group-assignment guard. Three rounds concurrently dispatch legacy Key-name saves and candidate context-policy saves, then verify protected account/monitor fields and Key limits. With process-local L1 disabled only in this fixture, alternating read-only `/v1/usage` requests verify versioned Redis snapshots and the candidate's current policy. These read-only probes must preserve migration history and every pre-existing billing count, including any rows from `--overlap-requests`. The original bill is checked by request ID and content at all four serial stages. The `mixed_shared_state` result records this narrower acceptance separately from `mixed_version_isolation_verified`, which remains false.

Both nodes then restart with L1 enabled and a 600-second TTL. After warming them, eviction of only the fixture's L2 entry must leave both nodes able to authenticate without repopulating Redis, proving process-local reuse. Disabling the Key through the old node must make both reject it with HTTP 401; restoring it through the candidate must make both return HTTP 200 again. Each transition has a three-second observation bound, well before cache expiry. The candidate policy and protected state must survive recovery. These results are recorded separately in `mixed_l1_invalidation`.

The L1 phase also removes subscription permissions only on its disposable Redis, closes pubsub connections, and saves a revocation while `PUBSUB NUMSUB` proves there are zero listeners. Permissions are restored in `finally`, including failed saves. Both subscribers must recover within 12 seconds and reject the revoked Key before restoration. The test repeats with each node writing, preserves partial results on failure, and leaves migration/account/policy state unchanged. This specifically checks missed-notification recovery; it does not assert immediate revocation during an ongoing partition.

The default `--l1-peer baseline` checks the old and new binaries together. For recovery after a fully drained upgrade, use `--l1-peer candidate`: only the final L1 pair uses two candidate processes; all earlier serial upgrade/rollback and shared-state stages still exercise both versions. `mixed_l1_invalidation.peer_kind` distinguishes the profiles. A passing candidate pair does not replace a failed baseline-compatibility result or permit an incompatible old node to continue serving strict products. The current subscriber surfaces Redis protocol errors to the existing service retry loop, reports acknowledged reconnects to invalidate stale L1 epochs, checks an idle socket after three seconds and bounds a missing heartbeat response to five more seconds. Cancellation closes pending reads. These are local recovery bounds, not a production revocation SLA. With source `06b1305e5`, the two-candidate profile passed the complete local exercise. Pairing the same candidate with the retained `2.21.0-ransub.3` binary recovered only one of two subscriptions and failed the recovery observation. Keep this failure visible and drain/replace old nodes before relying on the new behavior; no mixed-version isolation or production acceptance is inferred.

This proves a serial, drained rollout, shared configuration/authentication compatibility and cross-node L1 Key revocation/recovery on newly initialized disposable data. It does not prove strict scheduling/admission enforcement by old nodes, all cache/network failure modes, a restored production-data upgrade, upstream model quality or cache lifetime. Retain those acceptance items separately; passing shared-state probes do not authorize mixed-version production routing. Resource IDs and outcomes are written to the requested result; cleanup verifies ownership before removing its containers, network and extracted binaries. Unknown ownership, Docker errors and failed cleanup remain failures with retained evidence. Both release archives and any caller-supplied development binary are retained.

### Optional mixed migration history

The same 524-entry journal was observed on `2.25.5-ransub.9` (`6a1a140fa`)
and `2.25.5-ransub.14` (`191ee122b`). To check `.14`, set `--baseline` to
its pinned release directory in the **paired** example above and use two new
report paths. Run the standard command first and pass that `.14` report to
`--mixed-v2255-history`. A `.9` result cannot qualify `.14` or vice versa.
The standalone development mode remains limited to `.9` for mixed history.
Reproducing the journal does not copy or validate production business data.

Both runs must use the same baseline and candidate (archives, binaries, versions
and commits) and rollback SQL. The CLI checks the standard result's migration, startup,
login, rollback, re-upgrade and cleanup evidence and records its file digest as
`standard_result_sha256`. A standalone development binary uses the flag without
a result path and does not link the runs.

After the baseline creates 520 migration records in the
disposable database, the rehearsal inserts the [four legacy records](../../backend/internal/repository/testdata/v2255_mixed_history.sql)
used by the PostgreSQL integration test. It checks the SHA-256 of the full
524-entry filename-to-checksum map, encoded as compact JSON with sorted keys.
A mismatch stops the rehearsal before the candidate starts. The original
checksums must survive upgrade, rollback and re-upgrade. The result includes
`mixed_history_sha256`. The automatic release check excludes this exact test
fixture. Changes to adjacent SQL files and runtime migrations still count.
Omit the flag to exercise the standard archive history.
Both runs use synthetic business data. Keep the production copy check separate.

### Optional announcement rollback

For an upgrade from the pre-433 release, add `--announcement-rollback`.
The isolated API fixture checks that an old notice defaults off, enables it,
rejects a stale edit (HTTP 409), marks it read, and rejects visibility of
another audience's notice. It edits the
first notice with the old application and checks the edit, opt-in and read state
on re-upgrade before explicitly disabling the header. No public route is used.

### Optional standalone restart

Add `--admin-restart` for candidates with the in-process restart notifier. After
re-upgrade the isolated administrator requests a restart. The candidate must
return an operation ID, drain and exit successfully without a Docker stop.
The rehearsal replaces that container, verifies its executable, logs in again
and compares migration checksums, account settings and billing counts before
continuing shared-state checks. This does not exercise a production supervisor.

### Optional admin workbench and personal usage snapshots

Add `--overlap-requests --snapshot-until 2026-12-14T12:46:19Z` to `local-rehearse`.
Use a UTC cutoff at least 24 hours in the past. The original synthetic bill moves
into the middle of that fixed 24-hour window. Settled text turns populate a
separate rolling 24-hour window ending at the PostgreSQL clock.

After the text requests and again after re-upgrade, the candidate reads both
windows through the authenticated admin snapshot API. Each response must echo
the requested interval, contain all seven ready sections and include the exact
nonzero bill count. Each account / requested model / upstream model / service tier
bucket must match the stored requests, input/output tokens and cache read/write
tokens in `usage_logs`, including unknown dimensions. Split or merged buckets
must fail even when the account total is unchanged. Without supplier receipts,
supplier groups must stay pending. Results persist aggregate counts only.
`workbench` records four aggregate results. On both candidate starts, also
check the personal `/usage` list, statistics, product breakdown and hourly
snapshot through the fixture owner's authenticated user routes. Use adjacent
24-hour RFC3339 windows of the same historical model with the synthetic bill
exactly on their boundary. Also query three one-microsecond intervals just
before, at and after that instant. Expected counts are 0/1 and 0/1/0 on
all four routes; this detects truncated dates even if the chart echoes the
original timestamps. Verify the request ID, model, input/output and total
tokens, standard and actual cost, and the chart's exact hour (the fixture
DB session uses UTC, not the requested New York calendar zone). No extra
bills are inserted. `personal_usage` stores only the stage and aggregate
counts. These checks cover isolated data.
Production volumes and public login still require separate verification.

### Optional mixed-version control-plane check

Add `--overlap-config` to the same `local-rehearse` command to start an independently
identified baseline peer while the candidate is running. Both use the fixture's
PostgreSQL and Redis, with no published ports or access to real upstreams. The
normal drained upgrade/rollback stages remain unchanged. This option tests an
overlapping **management** phase; it does not authorize a rolling production rollout.

The check reads the persisted scheduling JSON, rather than trusting API defaults.
It verifies an old-node save, an old-client-shaped candidate save, two concurrent
saves, and an old-node account edit. Cache weight, TPS, session protection,
credentials, account pricing and paused monitoring fields must survive. A mismatch
returns a nonzero exit with `config_overlap.status=incompatible`, `failed_stage`
and the affected field names. No credentials or account contents are written to
the result. Existing peer names are protected before creation; cleanup uses
captured resource IDs. PostgreSQL uses an explicit `PGDATA` under fixture tmpfs,
including with images whose default data layout changed in PostgreSQL 18.

`config_overlap.status=compatible` covers only the tested source pair and
`priority_configuration_and_account_fields`. The broader
`mixed_version_isolation_verified` remains false: request ownership, shared
capacity, background tasks, non-text capabilities and cache lifetime need their
own evidence. In particular, a `2.21.0-ransub.9` writer drops the newer
`cache_weight` field; drain and retire that writer before managing newer policy.
An old-client save through a new server is not proof that an old binary is safe.

### Optional two-version Responses HTTP and native WebSocket request check

Add `--overlap-requests` to that same command; it can be combined with
`--overlap-config`. It starts an isolated upstream on the internal network and
uses the verified baseline and candidate binaries against the fixture's shared
PostgreSQL and Redis. No real supplier is contacted and no port is published.
The two synthetic accounts explicitly select native Responses HTTP and WebSocket
passthrough, avoiding an unrelated automatic capability probe changing the
protocol under test. WS mode routing is enabled only in the isolated fixture.

Two accounts in different product groups share one upstream Key with a total
ceiling of **1**, while retaining their individual ceilings of 2. Both directions
(baseline holding capacity / candidate requesting it, and the reverse) must
return the specific local admission 503 without another physical upstream call.
After completion, the other node must recover. Successful streams must have one
complete terminal and exactly one usage, billing claim and quote, attributed to
the original account, product group and fixed selling rate. The synthetic rates
0.12 and 0.15 are fixture examples, not supplier procurement prices.

HTTP client cancellation does **not** prove that upstream generation stopped:
the existing service drains upstream for final usage. In both directions the
check therefore requires capacity to remain occupied while that call is active,
with no replay. Only after the upstream terminal may capacity return; the drained
call must settle once and another request must succeed. Rejected requests must
create no usage, claim or quote. A mismatch remains a failed result, not a skipped
or relaxed assertion. Startup acknowledgement and failure logs always address
the particular node being started, not whichever node is currently primary.

`request_overlap.status=compatible` covers only
`responses_http_shared_key_capacity_cancellation_and_settlement` for that exact
binary pair. The same run additionally records `websocket_overlap`: both node
directions must enforce the shared ceiling across WS/WS, WS/HTTP and HTTP/WS,
with no extra physical generation or billing for six rejected requests. Each
recovery uses two turns on one real native WebSocket, preserving the preceding
response ID and verifying a unique usage/claim/quote per upstream turn, its
account, group, fixed selling rate and debit owner. The fixture codec uses only
Python's standard library, validates the handshake and frame bounds, negotiates
no compression, and contacts no external WebSocket service.

Eight additional cancellation cases cover both node directions with a normal
close or abrupt socket disconnect, with and without upstream-reported usage.
Each must stop physical upstream generation,
release the shared slot, and let the peer recover without replay or a successful
terminal on the cancelled client. Only the current turn's observed partial usage
(fixture input 3 / output 2) may settle once; earlier turns and invented final
usage must not be billed. When usage was not reported, the cancelled turn must
have no usage, billing-claim or quote row even after the peer settles. Its token
counts stay unknown, not measured zero; this does not prove the supplier incurred
no cost. Failure evidence retains the physical-release boundary
separately from settlement. The fixed `.5`/`.6` pair fails this check because its
ordinary, non-smart passthrough omits unfinished-turn usage; do not relax the
assertion or use that pair for a mixed-traffic rollout.

`billing_counts` records cumulative usage, deduplication claims and quotes.
The seeded historical bill contributes one usage row only. The HTTP cases add
8 settlements, the WS admission and continuation cases add 18, and cancellation
recovery adds 8 successful and 4 partial settlements. The expected counts are
`1/0/0 → 9/8/8 → 27/26/26 → 39/38/38` before the team phase.

When the upgrade introduces teams, `--overlap-requests` also starts a second
candidate after the baseline peer stops. On both candidates, team and personal
Keys take turns holding the same upstream slot. The HTTP cases include two
client disconnects. The team lease must remain until the upstream finishes,
and a local rejection must leave no extra lease or billing record. Each wallet
pays for four requests. `team_overlap` reports charges in units of 0.00000001 USD.
The rehearsal reconciles both wallet balances against the original deposit,
member quota and daily usage. Totals reach `47/46/46` with this phase.
The last totals must survive rollback, re-upgrade and both cache checks.
Without the request option they stay `1/0/0`. The old binary remains stopped
while any team Key exists. The test never enables mixed-version team traffic.

`websocket_overlap.status=compatible` covers only
`native_responses_websocket_capacity_continuation_and_settlement` for the exact
binary pair. `mixed_version_isolation_verified` stays **false**: regional
ownership, background jobs, other non-text capabilities and supplier cache
lifetime remain separate observations.
The normal drained upgrade,
rollback, re-upgrade and captured-ID cleanup still run. This check does not
authorize mixed-version production traffic or change the production rollout.

### Explicit two-turn tool verification

`local-tool-smoke` verifies the first approved non-text scenario: Responses
function calling. It reads `{"api_key":"TOKEN"}` from protected stdin, not a
command-line argument. With the repository's existing Python environment:

```powershell
python -B .github/release-tools/release_matrix.py local-tool-smoke `
  --base-url https://HOST/v1 --model MODEL --output RESULT_PATH
```

An optional `--proxy http://HOST:PORT` selects an explicit HTTP CONNECT proxy.
Without it, system proxy discovery is disabled. The probe identifies itself as
`RanSub2API-Tool-Verification/1.0`. It makes at most two application requests,
with no automatic retries; each may incur normal usage charges. The fixed local
tool only adds 7 and 11. No shell, remote execution, files or external side effects
are exposed to the model.

Turn one must produce one complete `add_numbers` call and matching streamed
arguments. Turn two returns the result using the same model/session, retains the
required history only in memory, and must end with one complete response containing
`18`. A text-only answer, missing arguments, failed/incomplete or duplicate terminal,
extra tool call or incorrect final answer fails verification. Results contain
request IDs, event types and only upstream-reported usage counters, never the API
key, encrypted history or full transcripts. HTTP failures retain the status and
server identity without storing private response bodies. Correlate each returned
request ID with exactly one usage record and the original upstream account before
claiming affinity and accounting acceptance. Inspect a failed result before any
new paid invocation.

This is an explicit business-path check, not an automatic monitor or a quality,
pricing, intelligence, cache-hit or reliability guarantee. It does not promote
text-probe evidence into tool eligibility or alter monitoring/scheduling policy.

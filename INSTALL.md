# Installation Guide:

## Requirements
Common:
- Docker + Docker Compose
- Go with automatic toolchain selection enabled, or Go 1.27.4 (the version used for the production server image)
- Flutter SDK
- Dart SDK (usually bundled with Flutter)
- GNU Make

Android phone targets additionally need:
- `adb`
- USB debugging enabled on the phone

Local run targets also need a ready device and its platform toolchain. Run
`flutter doctor -v` and `flutter devices` before starting the app:

- Windows and macOS default to an already running Android emulator. Set up the
  Android SDK, accept its licenses, and start an emulator in Android Studio.
  There is no tracked Windows desktop runner in this checkout.
- Linux defaults to its tracked desktop runner. Install the
  [Flutter Linux toolchain](https://docs.flutter.dev/platform-integration/linux/setup)
  (`clang`, CMake, Ninja, pkg-config, GTK 3 and C++ development libraries), plus
  `libsecret-1-dev` and `libjsoncpp-dev` for the pinned
  [secure-storage plugin](https://pub.dev/packages/flutter_secure_storage/versions/9.2.4).
  A graphical session with D-Bus and an unlocked Secret Service keyring is also
  needed; WSL additionally needs working Linux GUI support.
- The tracked macOS desktop runner additionally needs the
  [Xcode/CocoaPods toolchain](https://docs.flutter.dev/platform-integration/macos/setup)
  and the secure-storage plugin's Keychain Sharing capability. The checked-in
  entitlements do not enable that capability, so the default uses Android.

### Windows note
Native Windows builds use the Bash shell bundled with Git for Windows. Alternatively, run GNU Make and Bash inside WSL.

Use GNU Make from one of these:
- Git Bash
- MSYS2
- WSL
- mingw32-make

## Recommended first-time setup
From the repository root:

```bash
make bootstrap-dev
```

That will:
1. check the required tools
2. create `backend/.env` with development defaults
3. install Go and Flutter dependencies
4. start the backend Docker stack
5. run the PostgreSQL migrations
6. run Flutter code generation

## If you want custom backend credentials

Instead of defaults, run:

```bash
make backend-env
make deps
make backend-up
make backend-migrate
make frontend-codegen
```

## Local development flows
### Review summary upgrade

Apply `backend/migrations/02_review_summaries.sql`, then
`backend/migrations/03_review_cache_revisions.sql` explicitly before deploying
the backend that uses review summaries. The existing `make backend-migrate`
workflow applies every SQL file in filename order; fresh Docker databases apply
`01_init.sql`, `02_review_summaries.sql`, and `03_review_cache_revisions.sql` in
that order. Databases already using review summaries still need the third
migration. Startup verifies the summary/cache tables and maintenance triggers
and never applies migrations.

Uploads maintain compact card/day summaries and invalidate deck streak caches.
Deck performance refreshes its cache on the first read after history changes,
card moves/purges, or a UTC date change. Repeated reads reuse the cache. Dashboard
deck counts read card summaries directly; its user streak is also cached by
history revision and UTC date. The manifest reads a constant-size history
revision instead of counting all review logs.

Plan a maintenance window for this upgrade: the migration builds an index and
reconciles existing review history in one transaction, temporarily blocking
review writes. It retains every history row and rebuilds derived progress and
daily totals. Reapplying it performs the same reconciliation without adding
counts twice. Test against a copy of the existing database before rollout.

Deploy the database change first, then the backend. Database triggers maintain
summaries for both old and new backend writers during a rolling deployment.
If rolling back the backend, leave these additive tables, index, and triggers
in place; old writers remain compatible. No frontend update is needed for this
database change.

### Recover a Render Free service with an existing Neon database

If startup reports missing `review_card_totals`, `review_user_state`, or the
review maintenance triggers, the existing database has not finished migrations
02/03. The server intentionally stops without changing the schema. Render Free
does not need a shell or paid pre-deploy command for this recovery: run the
operator command below from your own computer. No JWT secret is required.

1. Take a Neon backup/branch and test the upgrade there first. Schedule a
   maintenance window: 02 locks review writes, reconciles existing history, and
   rebuilds derived progress and daily totals. Keep the existing Render database
   and JWT settings. Use the database owner role and Neon **direct** connection
   endpoint (disable connection pooling in Neon's connection dialog).
2. Install PostgreSQL `psql` 15 or newer and check out the backend version you
   intend to deploy. From the repository root, set connection fields for this
   terminal session. Copy the host, database, and role from the intended Neon
   project/branch; do not paste a connection URI into a command or `PGDATABASE`.

   PowerShell:

   ```powershell
   $env:PGHOST = 'ep-example.region.aws.neon.tech'
   $env:PGPORT = '5432'
   $env:PGDATABASE = 'neondb'
   $env:PGUSER = 'neondb_owner'
   $env:PGSSLMODE = 'require'
   psql -X --file=backend/scripts/upgrade-review-schema.psql
   ```

   Bash (including Git Bash/WSL):

   ```bash
   export PGHOST='ep-example.region.aws.neon.tech' PGPORT=5432
   export PGDATABASE='neondb' PGUSER='neondb_owner' PGSSLMODE=require
   psql -X --file=backend/scripts/upgrade-review-schema.psql
   # Equivalent, with GNU Make installed: make backend-upgrade
   ```

   `psql` prompts for the database password without displaying it. A local
   password file or an already configured session `PGPASSWORD` also works.
   Keep passwords out of shell history, command arguments, tracked files, and
   logs. The command displays the actual database, role, endpoint, and SSL
   connection, checks the configured database/role, then asks you to type the
   database name. Confirm the endpoint against Neon too: different projects can
   have the same database and role names. TCP connections without SSL and Neon
   pooled endpoints are refused before applying changes.
3. Wait for `Review schema verified` and a successful exit. The driver checks
   required columns, functions, index, and enabled trigger wiring. It accepts
   three states: a legacy database with no 02/03 objects (apply 02 then 03), a
   completed 02 with no 03 objects (apply only 03), or both stages ready (skip
   both). A normal repeat does not rebuild progress. If 02 runs, 03 always
   follows because 02 replaces a function enhanced by 03.
   Both files are transactional; SQL errors stop immediately. If interrupted,
   rerun the same command: an uncommitted file rolls back, and a committed 02 is
   skipped while missing 03 is applied. Partial stages, missing columns in
   existing tables, and missing, disabled, or mismatched triggers/indexes stop
   before either migration for diagnosis/backup recovery. The driver never
   treats an incomplete applied stage as permission to rebuild derived data.
   Readiness checks are structural; they do not certify arbitrary manual changes
   to function bodies or table constraints. Restore or investigate such drift.
4. Redeploy/restart the Render service. Verify the startup log no longer reports
   missing schema objects and `https://<your-service>.onrender.com/health` returns
   HTTP 200. Then sign in and check the dashboard and a review upload. If the
   command failed, keep the failed service stopped and resolve the reported SQL
   error before retrying; do not bypass the server's readiness check.

If `psql` cannot be installed, use Neon's SQL Editor on the verified project,
branch, and database, with the owner role. Run the **entire** contents of
`backend/migrations/02_review_summaries.sql`, wait for successful COMMIT, then run
the **entire** `backend/migrations/03_review_cache_revisions.sql` and wait for its
COMMIT. Never split these files into individual statements. If you already
confirmed 02 completed, apply only 03; whenever 02 is reapplied, apply 03 again.
This manual fallback does not perform the driver's skip/identity checks. Verify
startup and `/health` after both commits. Do not use `make backend-migrate` for
routine Neon recovery: it targets the local Docker database and replays all
files, including 02's history reconciliation.

> FOR PREVIOUS 1.2.0 USERS:
### Upgrade an existing PostgreSQL database to v1.3.0

Version 1.3.0 uses the PostgreSQL schema already present in version 1.2.0. Deploying it over that schema requires no migration. A new, empty database uses `backend/migrations/01_init.sql` through Docker initialization or `make backend-migrate`.

Keep the existing database connection when deploying the new backend. Startup checks the schema without applying migrations. Deck and card deletions remain recorded for offline devices. Sync identifies cards by UUID, so two separately created cards can have identical text and retain independent review histories.

The first API request after a restart schedules a background account check after two seconds. Health probes and an idle process do not schedule checks. Each process starts at most one pass per 15 minutes, with a five-second timeout. Concurrent replicas use a PostgreSQL advisory lock. A pass can remove up to 100 accounts marked deleted for at least 24 hours. This includes accounts already marked deleted before deployment. PostgreSQL cascades that deletion to their decks, cards, and dependent study records. The cooldown starts fresh on restart.

Earlier drafts of this branch included two additional migration scripts. They have been removed. If those drafts were applied to a separate database, check that database's foreign keys and review behavior before using it with this release.

Keep the existing strong `JWT_SECRET` across deploys. The API requires at least 32 characters. If the old secret needs replacement, existing users will have to sign in again. Set `TRUSTED_PROXY_CIDRS` only to the known addresses of reverse proxies that sanitize forwarding headers. Direct deployments can leave it unset.

### Client identity and authentication limits on Render

`TRUSTED_PROXY_CIDRS` is a comma-separated list of ingress IP addresses or CIDRs (IPv4 or IPv6). Empty or unset trusts no proxies: anonymous limits use the TCP peer IP, regardless of forwarding headers. Invalid entries, empty list items, unspecified addresses, and universal networks fail startup. Use only the smallest authoritative ingress ranges supplied by the platform operator. Do not infer trust from a sampled address, the Render region, private network ranges, published outbound IPs, or Cloudflare's public ranges: those need not identify the direct peer of this service. Never use `0.0.0.0/0` or `::/0`.

With an explicitly trusted TCP peer, the API uses only `X-Forwarded-For`. It combines repeated fields in order and scans the chain from right to left, stopping at the first untrusted hop. The trusted ingress must overwrite incoming forwarding data or append the actual connecting peer consistently. Missing or unusable forwarding data falls back to the TCP peer, so requests may share an ingress bucket. `X-Real-IP` and platform-specific identity headers are ignored. Equivalent textual IP addresses share one limiter bucket. Direct clients remain independent by peer IP.

[Render documents](https://render.com/articles/how-render-handles-ddos-attacks) that requests pass through Cloudflare and Render load balancers and that the app normally sees a proxy address. This does not establish the authoritative immediate-ingress CIDRs or header sanitation contract for this deployment. Obtain those details from Render for the specific service before filling `TRUSTED_PROXY_CIDRS`. The Blueprint leaves this value operator supplied (`sync: false`); [existing services and preview environments require manual environment configuration](https://render.com/docs/blueprint-spec#prompting-for-secret-values). It deliberately supplies no guessed CIDRs.

Before enabling this configuration in production, verify it on an isolated staging service with a disposable database:

1. Record the actual TCP peer and resolved client identity through temporary, access-restricted staging instrumentation. Keep this out of the public API and remove it after verification. Confirm every permitted ingress path and header sanitation behavior against the operator's authoritative configuration.
2. From two independent external networks, confirm distinct resolved identities through the same ingress. Using a temporarily reduced staging auth budget, confirm exhausting one client's shared login/register bucket does not throttle the other. Confirm repeated requests from the same client retain one identity and that external forwarding values cannot select that identity.
3. Verify requests from untrusted direct peers ignore forwarding headers. Recheck after a restart and an ingress/configuration change. Retain a dated result and the source of the trusted CIDRs; only then treat issue #8's Render acceptance criteria as verified.

The Docker regression tests simulate known peers and forwarding chains; they do not verify Render's actual network topology. No live Render validation has been performed by those tests. Limiter state is local to each API process and resets on restart; multiple replicas need a shared edge limit or distributed limiter for one global quota.

If authoritative ingress identity cannot be established, leave proxy trust empty and enforce anonymous authentication limits at a controlled edge. Configure a shared per-client rule for `POST /api/v1/auth/login` and `POST /api/v1/auth/register`, using the edge's validated connection identity, at 120 requests/minute with a burst of 60 (or a stricter equivalent supported by that provider). Apply it to every public hostname. Restrict origin access to that edge so the Render URL and alternate routes cannot bypass it. [Render web-service inbound restrictions require a Scale or Enterprise workspace](https://render.com/docs/inbound-ip-rules); otherwise use an origin authentication gate or a topology with equivalent origin protection before relying on edge enforcement. Verify both independent clients and origin restriction in staging. Render's built-in DDoS protection alone does not configure this application-specific rule. Keep the API's peer-based limits as defense in depth, allowing for clients sharing an ingress bucket.

### Public bug reporting

Automatic public issue publication is disabled by default, even when a GitHub token is present. The app offers the user a manual GitHub filing flow after an unavailable response; opening and submitting that public report remains the user's action. No private report inbox is configured by this repository.

To deliberately enable public automatic publication, an operator must enable both gates below. Review whether public automatic publication is appropriate for the deployment before enabling it:

1. Enable Issues and Actions for `Roonil03/Flashstep-Microlearner`. In **Actions**, check that **Publish app bug report** is enabled on `main`.
2. Set the repository Actions variable `BUG_REPORT_AUTOMATION_ENABLED` to `true`. Without this separate gate, the publication job is skipped, including dispatches from an older backend.
3. Create a fine-grained GitHub token scoped to this repository with **Actions → Read and write**. The workflow uses its own `GITHUB_TOKEN` with Issues write permission to publish the report. On Render, add `BUG_REPORT_GITHUB_TOKEN` under **Environment** and explicitly set `BUG_REPORT_AUTOMATION_ENABLED=true`, then redeploy. The Blueprint defaults that flag to `false`. For local Docker, use the backend's ignored `.env` file and recreate the app container. Keep the token private and rotate it before expiry.
4. When a user confirms a real public report, check **Actions → Publish app bug report** for the run, then **Issues** for the bot's post. A queued response means GitHub accepted the workflow request. If the job fails, inspect the run and rerun it after correcting the issue. The workflow checks for an existing report before posting again.

To disable publication, remove or set the repository variable to `false` and set the backend flag to `false`. If the token is missing or GitHub refuses access, check the backend logs for the configuration diagnostic. Users can file directly on GitHub when the app offers that option. After a timeout, wait one minute and retry the same report in the app. This preserves its ID for the workflow's duplicate check.

The backend remembers accepted and uncertain attempts for up to 30 days per running instance. After a restart or when filing manually, check existing Issues first and allow time for queued workflows to finish. A manually filed issue has a different author and cannot be matched by the bot's report marker.

> FOR NEW USERS
### Run the full app locally

Start the backend stack:

```bash
make backend-up
```

Then run Flutter on the default local device:

```bash
make frontend-run
```

On Linux this selects the Linux desktop and uses
`http://localhost:8080/api/v1`. On Windows and macOS it selects an already running
Android emulator and uses `http://10.0.2.2:8080/api/v1`. `make run-local` combines
both steps. Local run targets always pass an explicit API URL.

For an already running Android emulator, use its host-machine loopback alias:

```bash
make frontend-run-emulator
```

That selects an emulator and uses `http://10.0.2.2:8080/api/v1`. If more than one
emulator is running, use `make frontend-run-emulator FLUTTER_DEVICE=emulator-5554`
with its ID from `flutter devices`. Choose the target that matches the device:
the desktop's `localhost` cannot reach your computer from an Android emulator.

Set `API_BASE_URL` explicitly to use another backend with any run target:

```bash
make frontend-run API_BASE_URL=http://localhost:9090/api/v1
make frontend-run-emulator API_BASE_URL=http://10.0.2.2:9090/api/v1
```

The first example is for Linux desktop. On Windows/macOS, use the emulator
address in the second example. After separately configuring the macOS desktop
prerequisites above, select it explicitly with
`make frontend-run FLUTTER_DEVICE=macos API_BASE_URL=http://localhost:8080/api/v1`.
When overriding the device, also choose the API address reachable from it.

### Run the Go API on your host machine

If you want the API process to run outside Docker, while PostgreSQL stays in Docker:

```bash
make backend-up
make backend-run-local
```
<!-- 
That target temporarily overrides the DB connection to `localhost:5433` for the host-run Go process. -->

## Android phone development

To run against the local backend over USB, use:

```bash
make phone-dev
```

That runs:
- `adb reverse tcp:8080 tcp:8080`
- `flutter run --dart-define=API_BASE_URL=http://127.0.0.1:8080/api/v1`

So the phone can talk to your local backend through USB.
Use `make phone-dev FLUTTER_DEVICE=<phone-id>` to select a particular phone for
both ADB forwarding and Flutter, including when an emulator is also connected.
`make phone-install-dev` also starts the backend stack. The `API_BASE_URL`
override is supported here too; keep the default for the USB forwarding flow.

For device integration tests, set `FLASHSTEP_DEVICE_TEST=true` when building the debug APK. The test package is `com.example.frontend.uitest`. Before installing on a phone with Flashstep already installed, inspect the built APK with `aapt dump badging` and confirm its `package` line names `com.example.frontend.uitest`. When using `flutter drive`, pass that inspected file with `--use-application-binary`.

## Build APKs

The release targets generate Drift code and refresh Android plugin registration
for release, including immediately after a device test. Keep `integration_test`
in `dev_dependencies`. If invoking Flutter directly, use `flutter build apk --release`
after code generation. For a CI job that compiles with `--no-pub`, run
`make apk-release-prepare` after the last debug build or test. It uses
`flutter build apk --release --config-only` to generate the release registration
that `flutter build apk --release --no-pub` will reuse.

### Debug APK

```bash
make apk-debug
```

### Universal release APK

Release builds require a dedicated private signing key and fail when signing configuration is missing or uses the Android debug signer. Keep the existing release signing identity for updates to an installed app. A newly signed build cannot update an app signed with another key.

Copy `frontend/android/key.properties.example` to the ignored `frontend/android/key.properties`, then fill in the private keystore path, passwords and alias. Relative keystore paths are resolved from `frontend/android`. Alternatively, point `FLASHSTEP_SIGNING_PROPERTIES` to a protected properties file outside the checkout. Restrict access to both that file and the keystore to the release owner or CI secret store; never commit or upload either file. Debug builds continue to use the development signer.

```bash
make apk-release
```

Output:
- `frontend/build/app/outputs/flutter-apk/app-release.apk`

### Split-per-ABI release APKs

```bash
make apk-release-split
```

## Install on a connected Android phone

### Debug

```bash
make apk-install-debug
```

### Release

```bash
make apk-install-release
```

## Use it like a normal user

A release APK only behaves like a normal end-user app if the frontend is configured to talk to a backend URL the phone can actually reach.

All API requests use the same base URL. APK builds retain the default
`https://flashstep-api.onrender.com/api/v1`, including release builds. Only the
local run targets above supply a local URL automatically. To use another backend,
set `API_BASE_URL` on a Make target, for example
`make apk-release API_BASE_URL=https://your-backend.example/api/v1`, or pass
`--dart-define=API_BASE_URL=https://your-backend.example/api/v1` when invoking
Flutter directly. This replaces the previous local `api_config.dart`
configuration. Release builds require HTTPS.

For a debug build, set `API_BASE_URL` to your computer's LAN address when the phone is on the same network, or use `make phone-dev` for the USB/ADB flow with localhost. Local HTTP endpoints are supported in debug builds.

## Useful backend targets

```bash
make backend-logs
make backend-psql
make backend-down
make backend-reset
```

## Clean Flutter build artifacts

```bash
make clean
```

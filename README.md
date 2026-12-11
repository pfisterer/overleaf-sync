# overleaf-sync

Connects an Overleaf instance (the [Ayakaleaf fork](https://github.com/pfisterer/ayakaleaf-pro) with its module `access-hook`) to what the cloud self-service platform grants in LaTeX: openstack-management-api answers per person whether they may use Overleaf and with which compile time, AI assistant and storage. Root admins always may; anybody else when a budget with automatic approval that they may request from grants LaTeX at once. No LaTeX project is needed.

Since 0.4.0 the service writes no settings to Overleaf: Overleaf asks its **access hook** (`ACCESS_HOOK_URL`) at login and again while a person is active, this service answers, and the answer carries the person's settings, which Overleaf writes to the account itself (only when they differ). The old suspension mode (`SUSPEND`), the change stream, the sessions in Redis and the writes of compile time and AI flag by the full run are gone; no account was suspended by the service any more, so lifting its own old suspensions is gone as well.

## Access hook

`POST /v1/access` with `Authorization: Bearer <HOOK_TOKEN>` and `{"email", "sub", "user_id", "new_user", "admin", "event", "id_token"}` (`id_token` only at `event: "login"`: the person's Keycloak ID token of that login) answers:

- `{"action": "allow", "features": {"compileTimeout": <s>, "aiEnabled": <bool>, "storageQuotaMB": <MB>}}` for a person with access; Overleaf writes them to `features.compileTimeout` (the time limit of a compile, taken from the project owner), `aiFeatures.enabled` and `features.storageQuotaMB` (the storage of the projects the person owns; 0 means no limit);
- with `LLM_USER_KEY_URL`, at `event: "login"` with an `id_token`, the allow also carries the person's LLM key, `"ai": {"apiKey": "sk-app-…"}`, or `"ai": {"noQuota": true, "reason": "…"}` when llm-management-api definitely has none for them (no LLM tokens). The key comes from llm-management-api (`POST /v1/apps/overleaf/user-key` with `LLM_APP_TOKEN` and the person's `id_token`, since llm-management-api 0.3.0 required for Overleaf's client), so it is released only against a fresh login of exactly that person; Overleaf keeps it for the person's sessions and never writes it to its database. A recheck carries no key (Overleaf keeps the one it has); when llm-management-api fails, the person is still let in with their features, just without `ai` (Overleaf then asks them to log in again for the AI). Neither the key nor the ID token is logged;
- `{"action": "allow"}` without features for `admin: true`: Overleaf asks for an admin only at login and only for the key, so the answer is an allow whatever happens, with `ai` as above;
- `{"action": "deny", "message": {"de", "en"}, "link": {"url": PORTAL_URL, "label": {"de", "en"}}}` for anybody else: no access to LaTeX yet, access comes from a budget in the self-service that grants LaTeX (course or site), no project needed, then log in again;
- `401` for a wrong or missing token, `400` for a request without an email;
- `503` when os-mgt-api or the person's tokens cannot be read: unknown is never "no", Overleaf then keeps its last decision and the settings it wrote last.

The answer is kept per person: an allow `HOOK_ACCESS_MAX_AGE` (3 minutes), a deny only `HOOK_ACCESS_MIN_REFRESH` (15 s), after which it is asked again with fresh tokens, so that someone who just got LaTeX on a budget gets in. When os-mgt-api or the role provider fails, an answer younger than `HOOK_ACCESS_STALE_MAX` (15 minutes) still holds; a failing source is asked again for the same person at most every `HOOK_ACCESS_MIN_REFRESH`. `GET /healthz` answers `ok`.

## How it decides

1. The person's address goes to the role provider (`GET /v1/users/{email}/tokens`, with a resolve token), which answers with their tokens: `user:<email>`, `group:<id>` and `group:<id>#<relation>` for every group they are in.
2. These tokens, with the person's own `user:<email>`, go to openstack-management-api (`GET /v1/areas/latex/access?token=…&token=…`, with a service token), which answers `{"access", "compile_seconds", "ai", "storage_mb"}`: root admins always (the catalogue's max, AI on); anybody else by the approved budgets with automatic approval that name one of their tokens as eligible requester, what those grant at once of `latex-compile-seconds`, `latex-ai` and `latex-storage-mb` (the budget's effective limit, capped by the per-person limit of the approval). The most generous budget counts. A budget where a request waits for a decision gives no access.

## Full run

At start and every `SYNC_INTERVAL` (15 minutes) a full run reads all accounts (collection `users`, only `email` and `isAdmin`) and asks for every non-admin person whether they have access; it writes nothing and logs only counts (`users`, `admins`, `access`, `no_access`, `unresolved`). It stops after three failures of os-mgt-api in a row; then the cleanup waits for the next interval too.

## Cleanup of inactive projects and accounts (since 0.5.0)

After each successful full run, with `NOTIFY_URL` set (rules decided 04.12.2026):

- **Inactive** is a project nobody touched for `CLEANUP_INACTIVE_AFTER` (3 months): its last activity is the latest of `lastUpdated` (Overleaf sets it on every change of a doc or file, Git pushes included) and `lastOpened` (set whenever anybody opens the editor), its creation (the ObjectId's time) when neither is set. Trashed and archived projects count like any other. Only reading a project by Git clone or pull is no activity.
- **Warning:** exactly one event `overleaf.project.deletion_pending` (class `action`) to the notification service, to the owner and every collaborator with write access (invited, or by read-write link), with the project's name, the deletion date (`due`, `data.delete_at`) and the link `OVERLEAF_PUBLIC_URL/project/<id>`. The service treats the type as mandatory (no unsubscribe, always at once, no reminders) and writes the text in German and English, recommending Git on gitlab.dhbw.cloud or a download. The key is `overleaf-deletion:<project>:<last activity in ms>`, so a repeat after a crash is a duplicate and a new inactive period a new warning. Only once the service answered 202 `accepted` or `duplicate` is the warning recorded on the project: `overleafSync.deletionWarnedAt`, `deletionDueAt` (warning + `CLEANUP_DELETE_AFTER`), `deletionActivity`, `deletionKey`, `deletionNotify`.
- **Owners without access** (since 0.8.0): a project whose owner no longer has access is warned after `CLEANUP_NO_ACCESS_INACTIVE_AFTER` (30 days) and deleted `CLEANUP_NO_ACCESS_DELETE_AFTER` (30 days) later, unless somebody touched it or the owner got access back in between; the account follows once it owns no project. Log fields `warned_no_access` and `regained`.
- **Deletion:** a project still untouched at `deletionDueAt`, whose warning the service took, is soft-deleted through Overleaf itself (`POST /internal/cleanup/projects/<id>/delete` of the fork's module `cleanup-api`, `ProjectDeleter.deleteProject` with reason `inactivity`): it moves to `deletedProjects`, an admin can restore it, and Overleaf removes it for good after `OVERLEAF_PROJECT_HARD_DELETION_DELAY` (the cleanup asks Overleaf to expire, `CLEANUP_EXPIRE`). Overleaf refuses with 409 when somebody opened or edited it after the pass looked. Each deletion is recorded in the collection `overleafSyncDeletions` (kind, id, warning, outcome, time; no names or addresses).
- **Reset:** any activity after the warning clears the mark and resolves the event at the service; a new warning follows after the next inactive period.
- **Accounts:** an account is deleted (`POST /internal/cleanup/users/<id>/delete`, `UserDeleter.deleteUser` without mail) when the person has no access any more (os-mgt-api `GET /v1/areas/latex/access`, as for the hook) and owns no project, counting trashed ones and deleted ones not yet expired; never admins (Overleaf refuses them as well). The first person whose access cannot be read stops the account part of the pass.
- **Safety:** `CLEANUP_DRY_RUN` (default `true`) only counts and logs. Nothing happens in a pass unless Overleaf's database and the notification service (`GET /healthz`) both answered at its start; a failed warning stops the pass. At most `CLEANUP_MAX_WARNINGS` warnings, `CLEANUP_MAX_PROJECT_DELETIONS` project and `CLEANUP_MAX_ACCOUNT_DELETIONS` account deletions per pass; the rest waits. Every pass logs one line `cleanup` with counts only: `projects`, `inactive`, `warned`, `warn_skipped` (no recipient known), `due`, `deleted`, `kept` (warning not taken, or activity at the last moment), `reset`, `warned_no_access`, `regained`, `accounts_candidates`, `accounts_no_access`, `accounts_deleted`, `access_unknown`, `capped`, `dry_run` (in a dry run the counts say what would have happened).

Metrics (since 0.5.1): `GET /metrics` on `HOOK_ADDR` (Prometheus text, on the Docker network; the port is not published): `overleaf_sync_cleanup_actions_total{action="warned|deleted|reset|accounts_deleted"}` (real actions since the start, dry runs not counted), `overleaf_sync_cleanup_passes_total`, `overleaf_sync_cleanup_failed_passes_total`, `overleaf_sync_cleanup_last_pass_timestamp_seconds`, `overleaf_sync_cleanup_last_pass_success`, `overleaf_sync_cleanup_dry_run` and `overleaf_sync_cleanup_last_pass{count=…}` with the counts of the log line.

Project counts (since 0.7.0), aggregate only, no ids, names or people in any label; read from Mongo at start and every `PROJECT_STATS_INTERVAL` (5 minutes) and cached, a scrape never reaches Mongo: `overleaf_projects{state="all"}` (every project in the collection `projects`: active, archived and trashed count, since trashing and archiving are per-person flags; deleted projects in `deletedProjects` do not), `overleaf_projects{state="active_1d|active_7d|active_30d"}` (opened or changed within the window, the activity of the cleanup: latest of `lastUpdated` and `lastOpened`, the creation if neither is set), `overleaf_projects_created{window="1d|7d|30d"}` (created within the rolling window; the creation time is the timestamp of the project's ObjectId, Overleaf keeps no creation field; projects deleted since count too, through `deletedProjects.deleterData.deletedProjectId`, each project once), `overleaf_projects_refresh_timestamp_seconds` and `overleaf_projects_refresh_failures_total` (a failed refresh keeps the last counts).

Needs the fork 6.3.4-dhbw.7 or later with `CLEANUP_API_TOKEN` (same value on both sides) and a sender token of the notification service (`NOTIFY_TOKEN`, sender name `overleaf-sync`).

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `MONGO_URI` | `mongodb://mongo:27017/?directConnection=true` | Overleaf's MongoDB, only read |
| `MONGO_DB` | `sharelatex` | Overleaf's database |
| `OSMGT_URL` / `OSMGT_TOKEN` | — | openstack-management-api (0.8.100 or later for `storage_mb`, `GET /v1/areas/latex/access`) and its service read token |
| `ROLE_PROVIDER_URL` / `ROLE_PROVIDER_TOKEN` | — | Role provider and a resolve token |
| `SYNC_INTERVAL` | `15m` | Time between full runs (Go duration, at least 1m) |
| `PROJECT_STATS_INTERVAL` | `5m` | Time between two readings of the project counts for `/metrics` (at least 1m) |
| `HTTP_TIMEOUT` | `10s` | Time limit of every call of os-mgt-api and the role provider |
| `HOOK_TOKEN` | empty | Bearer token of the access hook (at least 16 characters); empty: no hook |
| `HOOK_ADDR` | `:8080` | Where the access hook listens |
| `HOOK_ACCESS_MAX_AGE` / `HOOK_ACCESS_MIN_REFRESH` / `HOOK_ACCESS_STALE_MAX` | `3m` / `15s` / `15m` | See "Access hook" |
| `PORTAL_URL` | `https://self-service.dhbw.cloud` | Where a deny links to |
| `LLM_USER_KEY_URL` / `LLM_APP_TOKEN` | empty | llm-management-api's user-key endpoint (e.g. `https://llm-api.llm.services.dhbw.cloud/v1/apps/overleaf/user-key`) and Overleaf's app token there (at least 32 characters); both or neither, without them no keys in the answers |
| `LLM_USER_KEY_TIMEOUT` | `5s` | Time limit of the key call at login; Overleaf's `ACCESS_HOOK_TIMEOUT_MS` must leave room for it and the access decision |
| `NOTIFY_URL` / `NOTIFY_TOKEN` | — | Notification service (base URL) and this service's sender token; without `NOTIFY_URL` no cleanup |
| `OVERLEAF_URL` / `CLEANUP_API_TOKEN` | `http://sharelatex:3000` / — | Overleaf's API process on the Docker network (port 3000 serves the private API router with `/internal/`; nginx on port 80 only reaches the web process, which answers `/internal/` with 403) and the token of the fork's cleanup API (at least 32 characters) |
| `OVERLEAF_PUBLIC_URL` | `https://sharelatex.services.dhbw.cloud` | Where the warning links a project (`/project/<id>`) |
| `CLEANUP_DRY_RUN` | `true` | Only count; `false` acts |
| `CLEANUP_INACTIVE_AFTER` / `CLEANUP_DELETE_AFTER` | `90d` / `90d` | Time without activity before the warning, time after the warning before the deletion (Go duration or days, `90d`; shorter for tests, at least `1m`) |
| `CLEANUP_NO_ACCESS_INACTIVE_AFTER` / `CLEANUP_NO_ACCESS_DELETE_AFTER` | `30d` / `30d` | The same for a project whose owner no longer has access (or whose owner's account is gone), so the projects and then the accounts of people who left go sooner; `0` = the normal periods. Asked once per pass and owner; when the access route fails the normal periods apply. If the owner has access again by the due date, the project is kept and its warning cleared |
| `CLEANUP_MAX_WARNINGS` / `CLEANUP_MAX_PROJECT_DELETIONS` / `CLEANUP_MAX_ACCOUNT_DELETIONS` | `100` / `20` / `20` | Caps per pass |
| `CLEANUP_EXPIRE` | `true` | Ask Overleaf to expire deleted projects and accounts after their restore time |
| `API_MODE` | `production` | `development`: coloured debug log |

`REDIS_*`, `PUBLISH_ON_INDIVIDUAL_CHANNELS`, `DRY_RUN`, `SUSPEND`, `WATCH` and `MASS_GUARD_*` of 0.3 are no longer read.

Example (Docker Compose, next to Overleaf's service `mongo`):

```yaml
  overleaf-sync:
    image: ghcr.io/pfisterer/overleaf-sync:0.5.2
    restart: always
    depends_on: [mongo]
    environment:
      OSMGT_URL: https://os-mgt-api.example.org
      ROLE_PROVIDER_URL: https://role-provider.example.org
    env_file: [overleaf-sync.env]   # OSMGT_TOKEN, ROLE_PROVIDER_TOKEN, HOOK_TOKEN, NOTIFY_URL, NOTIFY_TOKEN, CLEANUP_API_TOKEN, LLM_USER_KEY_URL, LLM_APP_TOKEN
```

## Development

```
make test     # unit tests (os-mgt-api client, access hook with its cache, features and LLM keys, llm-management-api client, full run, cleanup, cleanup API client)
make build    # ./tmp/build/overleaf-sync
make publish  # image for linux/amd64 to ghcr.io/pfisterer/overleaf-sync:<VERSION>
```

CI (GitHub Actions) runs vet, tests and govulncheck on every push and pull request, and on `main` pushes the image to `ghcr.io/pfisterer/overleaf-sync` (under the commit, and under `VERSION` and `latest` when that version is new).

## License

Licensed under the Apache License, Version 2.0; see [LICENSE](LICENSE). Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.

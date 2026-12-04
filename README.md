# overleaf-sync

Keeps the accounts of an Overleaf instance (Community Edition or a derivative such as Ayakaleaf) in line with what the cloud self-service platform grants in LaTeX: openstack-management-api answers per person whether they may use Overleaf and with which compile time and AI assistant. Root admins always may; anybody else when a budget with automatic approval that they may request from grants LaTeX at once. No LaTeX project is needed (since 0.3.0; before, access came from the members of LaTeX projects).

Who may log in is decided by Overleaf's **access hook** (`ACCESS_HOOK_URL` of the [Ayakaleaf fork](https://github.com/pfisterer/ayakaleaf-pro), module `access-hook`), which this service answers: Overleaf asks at login and again while a person is active, and shows a person without access a hint with a link to the self-service. The older **suspension mode** (`SUSPEND=true`), for an Overleaf without that hook, suspends everybody else instead (Overleaf admins never).

It runs next to Overleaf (for example as one more service in its Docker Compose stack), with access to Overleaf's MongoDB and Redis, and needs no change to Overleaf itself: it writes exactly the fields Overleaf already evaluates.

## Access hook

`POST /v1/access` with `Authorization: Bearer <HOOK_TOKEN>` and `{"email", "sub", "user_id", "new_user", "admin", "event"}` answers:

- `{"action": "allow"}` for a person with access (the same rule as below) and for `admin: true`;
- `{"action": "deny", "message": {"de", "en"}, "link": {"url": PORTAL_URL, "label": {"de", "en"}}}` for anybody else: no access to LaTeX yet, access comes from a budget in the self-service that grants LaTeX (course or site), no project needed, then log in again;
- `401` for a wrong or missing token, `400` for a request without an email;
- `503` when os-mgt-api or the person's tokens cannot be read: unknown is never "no", Overleaf then applies its own failure policy (the last decision holds).

The answer is kept per person: an allow `HOOK_ACCESS_MAX_AGE` (3 minutes), a deny only `HOOK_ACCESS_MIN_REFRESH` (15 s), after which it is asked again with fresh tokens, so that someone who just got LaTeX on a budget gets in. When os-mgt-api or the role provider fails, an answer younger than `HOOK_ACCESS_STALE_MAX` (15 minutes) still holds; a failing source is asked again for the same person at most every `HOOK_ACCESS_MIN_REFRESH`. For every person let in with a `user_id`, their account is compared soon (at most every 10 minutes), so the compile time and AI assistant of a new account do not wait for the next full run. `GET /healthz` answers `ok`.

Without `SUSPEND` the service suspends nobody and follows no change stream; every full run (the first at start) lifts all suspensions it set itself (marked `overleafSync.suspendedAt`) and only those, even when os-mgt-api cannot be reached. Further jobs over the accounts, such as a cleanup of long inactive ones, belong in this service as further loops next to the full run.

## How it decides

For every account (collection `users` of Overleaf's database):

1. The account's address goes to the role provider (`GET /v1/users/{email}/tokens`, with a resolve token), which answers with the person's tokens: `user:<email>`, `group:<id>` and `group:<id>#<relation>` for every group they are in.
2. These tokens, with the person's own `user:<email>`, go to openstack-management-api (`GET /v1/areas/latex/access?token=…&token=…`, with a service token), which answers `{"access", "compile_seconds", "ai"}`: root admins always (the catalogue's max, AI on); anybody else by the approved budgets with automatic approval that name one of their tokens as eligible requester, what those grant at once of `latex-compile-seconds` and `latex-ai` (the budget's effective limit, capped by the per-person limit of the approval). The longest compile time counts, and the AI assistant if any of them grants it. A budget where a request waits for a decision gives no access.

What is written:

| Situation | Written |
|---|---|
| Access | `features.compileTimeout` = compile time, `aiFeatures.enabled` = AI assistant; a suspension this service set is lifted (`suspended: false`) |
| No access, Overleaf admin (`isAdmin: true`) | nothing (a suspension this service set earlier is lifted) |
| No access, anybody else | with `SUSPEND`: `suspended: true`, the person's web sessions in Redis are deleted and their open editors disconnected; without: nothing (the access hook refuses the login) |

Notes on Overleaf's side, as found in its code:

- `suspended` is checked at login (also the OIDC, LDAP and SAML logins), for OAuth access tokens, personal access tokens (git bridge) and the MCP endpoint, but not for a session that already exists. That is why the sessions are deleted (set `UserSessions:{<userId>}`, keys `sess:<id>`) and `userRemovedFromProject` is published on `editor-events` for every project of the person, as Overleaf's admin panel does.
- The compile time limit of a project is taken from its **owner's** `features.compileTimeout`, not from whoever presses compile.
- `aiFeatures.enabled` is checked on every request of the AI assistant; a missing value means on.
- Overleaf's `refreshFeatures` (when an email address is confirmed or removed) may write the default features back; the change stream reports that and the value is restored.
- A suspension or its lifting is written to the account's audit log (`userAuditLogEntries`, `account-suspension` / `account-suspension-lifted`, `info.source: overleaf-sync`).
- Only suspensions this service set (marked in `overleafSync.suspendedAt` on the account) are ever lifted. An account an admin suspended by hand stays suspended.

## When it runs

- A full run over all accounts at start and every `SYNC_INTERVAL` (15 minutes).
- With `SUSPEND`, in between, MongoDB's change stream on `users`: a new account, or a change to its address, admin flag, suspension or features, is handled at once. Change streams need a replica set; a single-member one is enough (Overleaf's own toolkit runs MongoDB that way).

## What it never does

- **No change without knowledge.** If os-mgt-api fails for three accounts in a row, or for every account, a full run changes nothing at all (beyond lifting its own suspensions without `SUSPEND`); if a person's tokens or answer cannot be read, that person is left as they are. Unlike other consumers of the role provider, a failed lookup does not fall back to the person's own user token, since that would read as "in no group".
- **No mass suspension.** A full run that would suspend more than `MASS_GUARD_FRACTION` (default 50 %) of the active non-admin accounts and more than `MASS_GUARD_MIN` (default 2) of them changes nothing and logs an `ALARM` at error level. Between two full runs, the change stream may suspend at most as many accounts as that guard allows, and none before the first full run passed it.
- **Nothing in a dry run.** `DRY_RUN` is `true` unless set otherwise: the service only counts what it would change.

The log says per run only counts (`users`, `admins`, `access`, `no_access`, `unresolved`, `suspend`, …); single changes name the account's id, never its address.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `MONGO_URI` | `mongodb://mongo:27017/?directConnection=true` | Overleaf's MongoDB (must reach the primary) |
| `MONGO_DB` | `sharelatex` | Overleaf's database |
| `REDIS_ADDR` / `REDIS_PASSWORD` | `redis:6379` / empty | Overleaf's Redis (sessions, editor events) |
| `PUBLISH_ON_INDIVIDUAL_CHANNELS` | `false` | Same as Overleaf's setting: editor events per project channel |
| `OSMGT_URL` / `OSMGT_TOKEN` | — | openstack-management-api (0.8.99 or later, `GET /v1/areas/latex/access`) and its service read token |
| `ROLE_PROVIDER_URL` / `ROLE_PROVIDER_TOKEN` | — | Role provider and a resolve token |
| `SYNC_INTERVAL` | `15m` | Time between full runs (Go duration, at least 1m) |
| `HTTP_TIMEOUT` | `10s` | Time limit of every call of os-mgt-api and the role provider |
| `DRY_RUN` | `true` | Only count and log |
| `SUSPEND` | `false` | Old suspension mode: suspend accounts without access (with the change stream). Off: the access hook decides, the service lifts its own suspensions |
| `WATCH` | `true` | Follow the change stream between full runs (only with `SUSPEND`) |
| `HOOK_TOKEN` | empty | Bearer token of the access hook (at least 16 characters); empty: no hook |
| `HOOK_ADDR` | `:8080` | Where the access hook listens |
| `HOOK_ACCESS_MAX_AGE` / `HOOK_ACCESS_MIN_REFRESH` / `HOOK_ACCESS_STALE_MAX` | `3m` / `15s` / `15m` | See "Access hook" (replace `HOOK_PROJECTS_*` of 0.2) |
| `PORTAL_URL` | `https://self-service.dhbw.cloud` | Where a deny links to |
| `MASS_GUARD_FRACTION` / `MASS_GUARD_MIN` | `0.5` / `2` | See "What it never does" |
| `API_MODE` | `production` | `development`: coloured debug log (shows every would-be change of a dry run) |

Example (Docker Compose, next to Overleaf's services `mongo` and `redis`):

```yaml
  overleaf-sync:
    image: ghcr.io/pfisterer/overleaf-sync:0.3.0
    restart: always
    depends_on: [mongo, redis]
    environment:
      OSMGT_URL: https://os-mgt-api.example.org
      ROLE_PROVIDER_URL: https://role-provider.example.org
      DRY_RUN: "true"
    env_file: [overleaf-sync.env]   # OSMGT_TOKEN, ROLE_PROVIDER_TOKEN, HOOK_TOKEN
```

## Development

```
make test     # unit tests (decision, os-mgt-api client, fail-safe, guard, lifting, access hook and its cache, Mongo filters, Redis sessions)
make build    # ./tmp/build/overleaf-sync
make publish  # image for linux/amd64 to ghcr.io/pfisterer/overleaf-sync:<VERSION>
```

CI (GitHub Actions) runs vet, tests and govulncheck on every push and pull request, and on `main` pushes the image to `ghcr.io/pfisterer/overleaf-sync` (under the commit, and under `VERSION` and `latest` when that version is new).

## License

Licensed under the Apache License, Version 2.0; see [LICENSE](LICENSE). Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.

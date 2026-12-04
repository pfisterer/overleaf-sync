# overleaf-sync

Connects an Overleaf instance (the [Ayakaleaf fork](https://github.com/pfisterer/ayakaleaf-pro) with its module `access-hook`) to what the cloud self-service platform grants in LaTeX: openstack-management-api answers per person whether they may use Overleaf and with which compile time, AI assistant and storage. Root admins always may; anybody else when a budget with automatic approval that they may request from grants LaTeX at once. No LaTeX project is needed.

Since 0.4.0 the service writes nothing to Overleaf: Overleaf asks its **access hook** (`ACCESS_HOOK_URL`) at login and again while a person is active, this service answers, and the answer carries the person's settings, which Overleaf writes to the account itself (only when they differ). The old suspension mode (`SUSPEND`), the change stream, the sessions in Redis and the writes of compile time and AI flag by the full run are gone; no account was suspended by the service any more, so lifting its own old suspensions is gone as well.

## Access hook

`POST /v1/access` with `Authorization: Bearer <HOOK_TOKEN>` and `{"email", "sub", "user_id", "new_user", "admin", "event"}` answers:

- `{"action": "allow", "features": {"compileTimeout": <s>, "aiEnabled": <bool>, "storageQuotaMB": <MB>}}` for a person with access; Overleaf writes them to `features.compileTimeout` (the time limit of a compile, taken from the project owner), `aiFeatures.enabled` and `features.storageQuotaMB` (the storage of the projects the person owns; 0 means no limit);
- `{"action": "allow"}` without features for `admin: true` (Overleaf does not ask for admins anyway; their settings stay as they are);
- `{"action": "deny", "message": {"de", "en"}, "link": {"url": PORTAL_URL, "label": {"de", "en"}}}` for anybody else: no access to LaTeX yet, access comes from a budget in the self-service that grants LaTeX (course or site), no project needed, then log in again;
- `401` for a wrong or missing token, `400` for a request without an email;
- `503` when os-mgt-api or the person's tokens cannot be read: unknown is never "no", Overleaf then keeps its last decision and the settings it wrote last.

The answer is kept per person: an allow `HOOK_ACCESS_MAX_AGE` (3 minutes), a deny only `HOOK_ACCESS_MIN_REFRESH` (15 s), after which it is asked again with fresh tokens, so that someone who just got LaTeX on a budget gets in. When os-mgt-api or the role provider fails, an answer younger than `HOOK_ACCESS_STALE_MAX` (15 minutes) still holds; a failing source is asked again for the same person at most every `HOOK_ACCESS_MIN_REFRESH`. `GET /healthz` answers `ok`.

## How it decides

1. The person's address goes to the role provider (`GET /v1/users/{email}/tokens`, with a resolve token), which answers with their tokens: `user:<email>`, `group:<id>` and `group:<id>#<relation>` for every group they are in.
2. These tokens, with the person's own `user:<email>`, go to openstack-management-api (`GET /v1/areas/latex/access?token=…&token=…`, with a service token), which answers `{"access", "compile_seconds", "ai", "storage_mb"}`: root admins always (the catalogue's max, AI on); anybody else by the approved budgets with automatic approval that name one of their tokens as eligible requester, what those grant at once of `latex-compile-seconds`, `latex-ai` and `latex-storage-mb` (the budget's effective limit, capped by the per-person limit of the approval). The most generous budget counts. A budget where a request waits for a decision gives no access.

## Full run

At start and every `SYNC_INTERVAL` (15 minutes) a full run reads all accounts (collection `users`, only `email` and `isAdmin`) and asks for every non-admin person whether they have access; it writes nothing and logs only counts (`users`, `admins`, `access`, `no_access`, `unresolved`). It stops after three failures of os-mgt-api in a row. Further jobs over the accounts, such as the cleanup of long inactive ones (a reminder after 12 months, then deletion), belong in package `accounts` as further runs.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `MONGO_URI` | `mongodb://mongo:27017/?directConnection=true` | Overleaf's MongoDB, only read |
| `MONGO_DB` | `sharelatex` | Overleaf's database |
| `OSMGT_URL` / `OSMGT_TOKEN` | — | openstack-management-api (0.8.100 or later for `storage_mb`, `GET /v1/areas/latex/access`) and its service read token |
| `ROLE_PROVIDER_URL` / `ROLE_PROVIDER_TOKEN` | — | Role provider and a resolve token |
| `SYNC_INTERVAL` | `15m` | Time between full runs (Go duration, at least 1m) |
| `HTTP_TIMEOUT` | `10s` | Time limit of every call of os-mgt-api and the role provider |
| `HOOK_TOKEN` | empty | Bearer token of the access hook (at least 16 characters); empty: no hook |
| `HOOK_ADDR` | `:8080` | Where the access hook listens |
| `HOOK_ACCESS_MAX_AGE` / `HOOK_ACCESS_MIN_REFRESH` / `HOOK_ACCESS_STALE_MAX` | `3m` / `15s` / `15m` | See "Access hook" |
| `PORTAL_URL` | `https://self-service.dhbw.cloud` | Where a deny links to |
| `API_MODE` | `production` | `development`: coloured debug log |

`REDIS_*`, `PUBLISH_ON_INDIVIDUAL_CHANNELS`, `DRY_RUN`, `SUSPEND`, `WATCH` and `MASS_GUARD_*` of 0.3 are no longer read.

Example (Docker Compose, next to Overleaf's service `mongo`):

```yaml
  overleaf-sync:
    image: ghcr.io/pfisterer/overleaf-sync:0.4.0
    restart: always
    depends_on: [mongo]
    environment:
      OSMGT_URL: https://os-mgt-api.example.org
      ROLE_PROVIDER_URL: https://role-provider.example.org
    env_file: [overleaf-sync.env]   # OSMGT_TOKEN, ROLE_PROVIDER_TOKEN, HOOK_TOKEN
```

## Development

```
make test     # unit tests (os-mgt-api client, access hook with its cache and features, full run)
make build    # ./tmp/build/overleaf-sync
make publish  # image for linux/amd64 to ghcr.io/pfisterer/overleaf-sync:<VERSION>
```

CI (GitHub Actions) runs vet, tests and govulncheck on every push and pull request, and on `main` pushes the image to `ghcr.io/pfisterer/overleaf-sync` (under the commit, and under `VERSION` and `latest` when that version is new).

## License

Licensed under the Apache License, Version 2.0; see [LICENSE](LICENSE). Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.

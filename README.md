# overleaf-sync

Keeps the accounts of an Overleaf instance (Community Edition or a derivative such as Ayakaleaf) in line with the LaTeX projects of the cloud self-service platform: whoever is a member of an active LaTeX project may use Overleaf, with the compile time and the AI assistant their projects grant; everybody else is suspended. Overleaf admins are never suspended.

It runs next to Overleaf (for example as one more service in its Docker Compose stack), with access to Overleaf's MongoDB and Redis, and needs no change to Overleaf itself: it writes exactly the fields Overleaf already evaluates.

## How it decides

For every account (collection `users` of Overleaf's database):

1. The account's address goes to the role provider (`GET /v1/users/{email}/tokens`, with a resolve token), which answers with the person's tokens: `user:<email>`, `group:<id>` and `group:<id>#<relation>` for every group they are in.
2. The active LaTeX projects come from openstack-management-api (`GET /v1/areas/latex/projects`, with a service token), each with its members (`authorized_users`, the same token spelling) and its resources: `compile_seconds` (time limit of one compile run, default 180) and `ai` (1 or 0, default 1).
3. A person has access if any of their tokens is a member of any active LaTeX project, in any role. The level is the maximum over those projects: the longest compile time, and the AI assistant if any project allows it.

What is written:

| Situation | Written |
|---|---|
| Access | `features.compileTimeout` = compile time, `aiFeatures.enabled` = AI assistant; a suspension this service set is lifted (`suspended: false`) |
| No access, Overleaf admin (`isAdmin: true`) | nothing (a suspension this service set earlier is lifted) |
| No access, anybody else | `suspended: true`, the person's web sessions in Redis are deleted and their open editors disconnected |

Notes on Overleaf's side, as found in its code:

- `suspended` is checked at login (also the OIDC, LDAP and SAML logins), for OAuth access tokens, personal access tokens (git bridge) and the MCP endpoint, but not for a session that already exists. That is why the sessions are deleted (set `UserSessions:{<userId>}`, keys `sess:<id>`) and `userRemovedFromProject` is published on `editor-events` for every project of the person, as Overleaf's admin panel does.
- The compile time limit of a project is taken from its **owner's** `features.compileTimeout`, not from whoever presses compile.
- `aiFeatures.enabled` is checked on every request of the AI assistant; a missing value means on.
- Overleaf's `refreshFeatures` (when an email address is confirmed or removed) may write the default features back; the change stream reports that and the value is restored.
- A suspension or its lifting is written to the account's audit log (`userAuditLogEntries`, `account-suspension` / `account-suspension-lifted`, `info.source: overleaf-sync`).
- Only suspensions this service set (marked in `overleafSync.suspendedAt` on the account) are ever lifted. An account an admin suspended by hand stays suspended.

## When it runs

- A full run over all accounts at start and every `SYNC_INTERVAL` (15 minutes).
- In between, MongoDB's change stream on `users`: a new account, or a change to its address, admin flag, suspension or features, is handled at once. Change streams need a replica set; a single-member one is enough (Overleaf's own toolkit runs MongoDB that way).

## What it never does

- **No change without knowledge.** If the project list cannot be read, a full run changes nothing at all; if a person's tokens cannot be read, that person is left as they are. Unlike other consumers of the role provider, a failed lookup does not fall back to the person's own user token, since that would read as "in no group".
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
| `OSMGT_URL` / `OSMGT_TOKEN` | — | openstack-management-api and its service token |
| `PROJECTS_FILE` | empty | Read the projects from a file in the endpoint's format instead (for a dry run without os-mgt-api); wins when set |
| `ROLE_PROVIDER_URL` / `ROLE_PROVIDER_TOKEN` | — | Role provider and a resolve token |
| `SYNC_INTERVAL` | `15m` | Time between full runs (Go duration, at least 1m) |
| `HTTP_TIMEOUT` | `10s` | Time limit of every call of os-mgt-api and the role provider |
| `DRY_RUN` | `true` | Only count and log |
| `WATCH` | `true` | Follow the change stream between full runs |
| `MASS_GUARD_FRACTION` / `MASS_GUARD_MIN` | `0.5` / `2` | See "What it never does" |
| `API_MODE` | `production` | `development`: coloured debug log (shows every would-be change of a dry run) |

Example (Docker Compose, next to Overleaf's services `mongo` and `redis`):

```yaml
  overleaf-sync:
    image: ghcr.io/pfisterer/overleaf-sync:0.1.0
    restart: always
    depends_on: [mongo, redis]
    environment:
      OSMGT_URL: https://os-mgt-api.example.org
      ROLE_PROVIDER_URL: https://role-provider.example.org
      DRY_RUN: "true"
    env_file: [overleaf-sync.env]   # OSMGT_TOKEN, ROLE_PROVIDER_TOKEN
```

## Development

```
make test     # unit tests (decision, levels, fail-safe, guard, Mongo filters, Redis sessions)
make build    # ./tmp/build/overleaf-sync
make publish  # image for linux/amd64 to ghcr.io/pfisterer/overleaf-sync:<VERSION>
```

CI (GitHub Actions) runs vet, tests and govulncheck on every push and pull request, and on `main` pushes the image to `ghcr.io/pfisterer/overleaf-sync` (under the commit, and under `VERSION` and `latest` when that version is new).

## License

Licensed under the Apache License, Version 2.0; see [LICENSE](LICENSE). Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.

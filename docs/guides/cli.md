# The hangar command line

The `hangar` binary is the server and also a client of a running server's
REST API. Besides [Config-as-Code](config-as-code.md) (`apply`, `diff`,
`export`) it has commands for everyday work from a terminal or CI job.

## Signing in

Create a token in the web UI (**Access → Tokens**) or with
`hangar admin token create`, then:

```sh
echo "$TOKEN" | hangar login --server https://hangar.example.com --token-stdin
```

`login` checks the token (`GET /api/v1/me`) and saves the server and token in
`~/.config/hangar/credentials.json` (macOS: `~/Library/Application Support/hangar/`),
readable by you only; `$HANGAR_CREDENTIALS` names another file. Every command
then uses them when `--server`/`$HANGAR_URL` and `$HANGAR_TOKEN`/`--token-file`
are not given. A token from the environment wins over the saved one.
`hangar logout` deletes the file.

## Commands

| Command | What it does |
|---|---|
| `hangar search QUERY [--limit N] [--json]` | Finds packages; the query takes the search qualifiers of the web UI: `format:npm`, `repo:npm-hosted`, `sha256:ab12`, `cve:CVE-2024-…` |
| `hangar promote --repository SRC --name NAME --version V --to DST [--namespace NS] [--move] [--max-severity critical\|high\|medium\|low] [--note TEXT] [--wait DURATION] [--json]` | [Promotes](promotion.md) a version without rebuilding it. Into a repository whose promotions need approval it says the request waits (nothing copied); `--wait 30m` waits for the decision and fails when it is rejected or not made in time |
| `hangar upload --repository RAW [--to DIR] FILE...` | Uploads files to a [raw](raw.md) hosted repository |
| `hangar doctor [--json]` | Prints the server's health: state, version, nodes, dependency checks and problems |
| `hangar bundle export --repository NAME [--component ID]... -o FILE` / `hangar bundle import --repository NAME FILE` | Moves versions to a server that cannot reach this one ([Offline bundles](offline-bundles.md)) |

`doctor` exits 0 when the server is healthy, 2 when it is degraded and 1 when
it is down or cannot be asked, so it can gate a deployment step:

```sh
hangar doctor || { echo "Hangar is not healthy"; exit 1; }
```

Examples:

```sh
hangar search format:docker payments
hangar promote --repository docker-staging --namespace team --name payments-api \
  --version 2.14.0 --to docker-prod --max-severity high
hangar upload --repository raw-releases --to tools/1.4.0 dist/tool-linux-amd64 dist/tool-darwin-arm64
```

Every command takes `--server`, `--token-file` and `--timeout`. The token is
never printed; a plain-HTTP server other than localhost gets a warning.

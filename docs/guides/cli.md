# The hangar command line

The `hangar` binary is the server and also a client of a running server's
REST API. Besides [Config-as-Code](config-as-code.md) (`apply`, `diff`,
`export`) it has commands for everyday work from a terminal or CI job.

## Install on a workstation

Each release has the binary for Linux (amd64, arm64), macOS (Apple silicon
`hangar-darwin-arm64`, Intel `hangar-darwin-amd64`) and Windows
(`hangar-windows-amd64.exe`), signed and listed in `SHA256SUMS`
([verify a release](../deploy/verify-release.md)):

```sh
curl -fsSLo hangar https://github.com/ismoilovdevml/hangar/releases/latest/download/hangar-darwin-arm64
chmod +x hangar && sudo mv hangar /usr/local/bin/
```

macOS marks a downloaded binary as quarantined; `xattr -d com.apple.quarantine
/usr/local/bin/hangar` clears it. The macOS and Windows builds are for the
commands below; the server runs on Linux.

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

You can also sign in with your password. The CLI then creates a personal
access token with your current privileges (30 days; `--expires` changes it),
signs the session out and saves the token; the password is not saved:

```sh
hangar login --server https://hangar.example.com --username alice
```

It asks for the password, and for the code when two-factor sign-in is on.
In scripts, pass the password (and, if asked, the code on the next line) on
standard input with `--password-stdin`, or the code with `--otp`;
`--realm ldap` signs in a directory user.

## Commands

| Command | What it does |
|---|---|
| `hangar search QUERY [--limit N] [--json]` | Finds packages; the query takes the search qualifiers of the web UI: `format:npm`, `repo:npm-hosted`, `sha256:ab12`, `cve:CVE-2024-…` |
| `hangar promote --repository SRC --name NAME --version V --to DST [--namespace NS] [--move] [--max-severity critical\|high\|medium\|low] [--note TEXT] [--wait DURATION] [--json]` | [Promotes](promotion.md) a version without rebuilding it. Into a repository whose promotions need approval it says the request waits (nothing copied); `--wait 30m` waits for the decision and the copy, and fails when it is rejected, fails or is not done in time |
| `hangar upload --repository RAW [--to DIR] FILE...` | Uploads files to a [raw](raw.md) hosted repository |
| `hangar doctor [--json]` | Prints the server's health: state, version, nodes, dependency checks and problems |
| `hangar bundle export --repository NAME [--component ID]... -o FILE` / `hangar bundle import --repository NAME FILE` | Moves versions to a server that cannot reach this one ([Offline bundles](offline-bundles.md)) |
| `hangar osv download [--ecosystem NAME]... [--url BASE] -o DIR` / `hangar osv import FILE...` | Downloads OSV's advisory exports on a connected machine and imports them into an offline server ([Offline OSV database](vulnerabilities.md#offline-osv-database)) |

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

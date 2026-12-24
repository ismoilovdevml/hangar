// Command hangar is the Hangar package registry server.
//
//	hangar serve   [--config hangar.yaml] [--migrate]
//	hangar migrate [--config hangar.yaml] up|down|status|version
//	hangar db      backup|restore [--config hangar.yaml] ...
//	hangar admin   bootstrap | reset-password | mfa reset | token create ...
//	hangar apply   -f FILE|DIR --server URL [--prune --apply-set NAME] [--dry-run]
//	hangar diff    -f FILE|DIR --server URL
//	hangar export  --server URL
//	hangar login | logout | search | promote | upload | doctor | bundle | osv
//	hangar version [--json]
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	// Time zones of replication pause windows on hosts and images without
	// a zoneinfo database.
	_ "time/tzdata"

	"github.com/ismoilovdevml/hangar/internal/version"
)

const usage = `Hangar — self-hosted package registry

Usage:
  hangar serve   [--config FILE] [--migrate]       run the server
  hangar migrate [--config FILE] up|down|status|version
                                                    manage the database schema
  hangar db      backup [--config FILE] -o FILE   write a backup of the database (no pg_dump needed)
  hangar db      restore [--config FILE] FILE     restore a backup into an empty database
  hangar admin   bootstrap --username NAME --password-stdin
                                                    create the first administrator
  hangar admin   reset-password --user NAME        print a one-time password for a local user
  hangar admin   mfa reset --username NAME         turn off a user's two-factor sign-in (lost device)
  hangar admin   token create --user NAME --name LABEL --scopes LIST [--expires 90d]
                                                    create a personal access token
  hangar admin   rotate-secrets [--dry-run] [--downgrade]
                                                    re-encrypt stored secrets with security.secret_key
                                                    (--downgrade: hgs1 format, before going back to v0.1.x)
  hangar apply   -f FILE|DIR [--dry-run] [--prune --apply-set NAME] --server URL
                                                    make a server match resource documents
  hangar diff    -f FILE|DIR --server URL           print what apply would change
                                                    (exit 0 no changes, 2 changes, 1 error)
  hangar export  [--kind LIST] --server URL        write the server's configuration as documents
  hangar login   --server URL [--token-stdin]      check a token and save it with the server
  hangar login   --server URL --username NAME [--password-stdin] [--otp CODE]
                                                    sign in with a password (and two-factor code)
                                                    and save a new access token
  hangar logout                                     forget the saved server and token
  hangar search  QUERY [--limit N] [--json]         find packages (format:npm, repo:NAME, sha256:HEX)
  hangar promote --repository SRC --name NAME --version V --to DST [--namespace NS] [--move] [--max-severity S]
                                                    copy a tested version to another hosted repository
  hangar upload  --repository RAW [--to DIR] FILE...
                                                    upload files to a raw hosted repository
  hangar doctor  [--json]                           report the server's health (exit 0 ok, 2 degraded, 1 down)
  hangar bundle  export --repository NAME [--component ID]... -o FILE
                                                    write versions to an offline bundle
  hangar bundle  import --repository NAME FILE      publish a bundle into a hosted repository
  hangar osv     download [--ecosystem NAME]... -o DIR
                                                    download OSV exports for an offline server
  hangar osv     import FILE...                     import OSV exports into the offline database
  hangar plan-migration --from nexus|artifactory|harbor|gitlab --url URL [--username U --password-stdin] [-o DIR]
                                                    write the Hangar repositories and import tasks that
                                                    replace another repository manager's
  hangar version [--json]                           print build information

Configuration is read from --config (or $HANGAR_CONFIG) and HANGAR_* environment
variables; see hangar.example.yaml. apply, diff, export and the client commands
talk to a running server over the REST API and read the token from
$HANGAR_TOKEN, --token-file or what hangar login saved; see
docs/guides/config-as-code.md and docs/guides/cli.md.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// clientContext ends with Ctrl-C or SIGTERM, so a client command (an
// upload, an export) stops its requests instead of being cut off. Only the
// client commands ask for it: serve and admin handle signals themselves.
func clientContext() context.Context {
	ctx, _ := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	return ctx
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "serve":
		err = serveCmd(args[1:], stderr)
	case "admin":
		err = adminCmd(args[1:], stdin, stdout, stderr)
	case "migrate":
		err = migrateCmd(args[1:], stdout, stderr)
	case "db":
		err = dbCmd(args[1:], stdout, stderr)
	case "apply", "diff", "export":
		err = cacCommand(clientContext(), args[0], args[1:], stdin, stdout, stderr)
	case "login", "logout", "search", "promote", "upload", "doctor", "bundle", "osv":
		err = clientCommand(clientContext(), args[0], args[1:], stdin, stdout, stderr)
	case "plan-migration":
		err = planMigrationCmd(clientContext(), args[1:], stdin, stdout, stderr)
	case "version", "--version", "-v":
		err = versionCmd(args[1:], stdout)
	case "help", "-h", "--help":
		_, _ = fmt.Fprint(stdout, usage)
		return 0
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if code, ok := errors.AsType[exitCode](err); ok {
		return int(code)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "hangar %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func versionCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "print as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	info := version.Get()
	if *asJSON {
		return json.NewEncoder(stdout).Encode(info)
	}
	_, err := fmt.Fprintf(stdout, "hangar %s (commit %s, built %s, %s)\n", info.Version, orUnknown(info.Commit), orUnknown(info.Date), info.GoVersion)
	return err
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

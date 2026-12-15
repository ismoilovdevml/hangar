package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ismoilovdevml/hangar/internal/cac"
	"github.com/ismoilovdevml/hangar/internal/migrate"
)

// planMigrationCmd is hangar plan-migration: read another repository
// manager's repositories and write the Hangar repositories that replace
// them (for hangar apply) and the import tasks of their hosted content.
func planMigrationCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := cliFlagSet("plan-migration", stderr)
	from := fs.String("from", "nexus", "the source: nexus (Nexus Repository 3), artifactory (JFrog Artifactory), harbor or gitlab (the package and container registries of GitLab projects)")
	src := fs.String("url", "", "the source's base URL, e.g. https://nexus.example.com, https://acme.jfrog.io/artifactory, https://harbor.example.com, https://gitlab.example.com (required)")
	user := fs.String("username", "", "a source user that may read the repository settings")
	passStdin := fs.Bool("password-stdin", false, "read the source password from standard input")
	out := fs.String("o", "hangar-migration", "directory to write repositories.yaml and import-tasks.json to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *src == "" {
		return errors.New("--url is required")
	}
	read := map[string]func(context.Context, *migrate.Client) (*migrate.Plan, error){
		"nexus": migrate.Nexus, "artifactory": migrate.Artifactory, "harbor": migrate.Harbor, "gitlab": migrate.GitLab}[*from]
	if read == nil {
		return fmt.Errorf("--from %q: give nexus, artifactory, harbor or gitlab", *from)
	}
	c := &migrate.Client{BaseURL: *src, Username: *user}
	if *passStdin {
		b, err := io.ReadAll(io.LimitReader(stdin, 64<<10))
		if err != nil {
			return err
		}
		c.Password = strings.TrimRight(string(b), "\r\n")
	}
	plan, err := read(ctx, c)
	if err != nil {
		return err
	}
	if len(plan.Repositories) == 0 {
		return migrate.ErrNoRepositories
	}
	if err := os.MkdirAll(*out, 0o750); err != nil {
		return err
	}
	// Repository settings can hold proxy credentials: readable by the owner only.
	f, err := os.OpenFile(filepath.Join(*out, "repositories.yaml"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(f, "# Repositories moved from %s. Review, then: hangar apply -f %s\n", plan.Source, filepath.Join(*out, "repositories.yaml"))
	enc := yaml.NewEncoder(f)
	enc.SetIndent(2)
	for _, r := range plan.Repositories {
		doc := map[string]any{"apiVersion": cac.APIVersion, "kind": cac.KindRepository,
			"metadata": map[string]any{"name": r.Name, "labels": map[string]string{"migrated-from": plan.Kind}}, "spec": r.Spec}
		if err := enc.Encode(doc); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := enc.Close(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	tasks, _ := json.MarshalIndent(plan.ImportTasks(), "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "import-tasks.json"), append(tasks, '\n'), 0o600); err != nil {
		return err
	}
	counts := map[string]int{}
	for _, r := range plan.Repositories {
		counts[r.Type]++
	}
	_, _ = fmt.Fprintf(stdout, "%d repositories to create (%d hosted, %d proxy, %d group) in %s/repositories.yaml;\n%d import tasks in %s/import-tasks.json (fill in the source credentials).\n",
		len(plan.Repositories), counts["hosted"], counts["proxy"], counts["group"], *out, counts["hosted"], *out)
	for _, s := range plan.Skipped {
		_, _ = fmt.Fprintf(stdout, "  skipped %s (%s): %s\n", s.Name, s.Format, s.Reason)
	}
	return nil
}

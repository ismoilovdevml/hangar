package config

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// chartSchema is the Helm chart's values schema; its config property is
// the configuration file the chart renders.
const chartSchema = "../../deploy/helm/hangar/values.schema.json"

// configPaths lists every setting of t (a struct) by YAML path, with the
// JSON schema type its value has.
func configPaths(t reflect.Type, prefix string, out map[string]string) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" || !f.IsExported() {
			continue
		}
		path := prefix + name
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch {
		case ft == reflect.TypeFor[time.Duration]():
			out[path] = "duration"
		case ft.Kind() == reflect.Struct:
			out[path] = "object"
			configPaths(ft, path+".", out)
		case ft.Kind() == reflect.Map:
			out[path] = "map"
		case ft.Kind() == reflect.Slice:
			out[path] = "array"
		case ft.Kind() == reflect.Bool:
			out[path] = "boolean"
		case ft.Kind() == reflect.String:
			out[path] = "string"
		case ft.Kind() >= reflect.Int && ft.Kind() <= reflect.Uint64:
			out[path] = "integer"
		case ft.Kind() == reflect.Float32 || ft.Kind() == reflect.Float64:
			out[path] = "number"
		default:
			out[path] = "unknown:" + ft.String()
		}
	}
}

type schemaNode struct {
	Properties           map[string]*schemaNode `json:"properties"`
	AdditionalProperties any                    `json:"additionalProperties"`
}

func schemaPaths(n *schemaNode, prefix string, out map[string]bool) {
	for k, v := range n.Properties {
		out[prefix+k] = true
		schemaPaths(v, prefix+k+".", out)
	}
}

// The chart's schema knows every setting of the configuration file, and
// no other: values.yaml config is validated (a misspelt key fails helm
// install) and cannot drift from internal/config.
func TestHelmSchemaMatchesConfig(t *testing.T) {
	raw, err := os.ReadFile(chartSchema)
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Properties map[string]*schemaNode `json:"properties"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	cfg := root.Properties["config"]
	if cfg == nil {
		t.Fatal("values.schema.json has no config property")
	}
	want := map[string]string{}
	configPaths(reflect.TypeFor[Config](), "", want)
	have := map[string]bool{}
	schemaPaths(cfg, "", have)

	var missing, stale, open []string
	for p, typ := range want {
		if !have[p] {
			missing = append(missing, p+"\t"+typ)
		}
	}
	for p := range have {
		if _, ok := want[p]; !ok {
			stale = append(stale, p)
		}
	}
	// Every object that maps a Go struct refuses unknown keys.
	var check func(n *schemaNode, path string)
	check = func(n *schemaNode, path string) {
		if (path == "" || want[path] == "object") && n.AdditionalProperties != false {
			open = append(open, path)
		}
		for k, v := range n.Properties {
			p := k
			if path != "" {
				p = path + "." + k
			}
			check(v, p)
		}
	}
	check(cfg, "")
	slices.Sort(missing)
	slices.Sort(stale)
	slices.Sort(open)
	if len(missing) > 0 {
		t.Errorf("%d settings missing from %s config:\n%s", len(missing), chartSchema, strings.Join(missing, "\n"))
	}
	if len(stale) > 0 {
		t.Errorf("%d keys in %s config that are no setting:\n%s", len(stale), chartSchema, strings.Join(stale, "\n"))
	}
	if len(open) > 0 {
		t.Errorf("%d objects in %s config without additionalProperties: false:\n%s", len(open), chartSchema, strings.Join(open, "\n"))
	}
}

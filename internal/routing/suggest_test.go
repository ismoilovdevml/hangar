package routing_test

import (
	"fmt"
	"testing"

	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/routing"
)

func TestSuggest(t *testing.T) {
	for _, c := range []struct {
		format string
		names  []string
		want   string
	}{
		{"nuget", []string{"Northwind.Common.Utils", "Northwind.Data", "northwind.data", "Tool"}, "Northwind.*:2 Tool:1"},
		{"npm", []string{"@contoso/ui", "@contoso/api", "left-pad"}, "@contoso/*:2 left-pad:1"},
		{"maven", []string{"com.northwind:utils", "com.northwind:core", "org.x:y"}, "com.northwind:2 org.x:1"},
		{"go", []string{"git.example.com/corp/a", "git.example.com/corp/b/v2", "example.com/m"}, "git.example.com/corp:2 example.com/m:1"},
		{"pypi", []string{"northwind-utils", "northwind_core", "solo"}, "northwind-*:1 northwind_*:1 solo:1"},
		{"docker", []string{"team/app", "team/api", "nginx"}, "team/*:2 nginx:1"},
		{"helm", []string{"northwind-api", "northwind-web"}, "northwind-*:2"},
		{"ansible", []string{"northwind_it.tools", "northwind_it.net", "community.general"}, "northwind_it.*:2 community.*:1"},
	} {
		got := ""
		for _, s := range routing.Suggest(c.format, c.names) {
			if got != "" {
				got += " "
			}
			got += fmt.Sprintf("%s:%d", s.Pattern, s.Matches)
			for _, ex := range s.Examples {
				if !core.MatchRoutingPattern(c.format, s.Pattern, ex) {
					t.Errorf("%s: pattern %q does not match its example %q", c.format, s.Pattern, ex)
				}
			}
		}
		if got != c.want {
			t.Errorf("Suggest(%s) = %q, want %q", c.format, got, c.want)
		}
	}
	many := make([]string, 0, 80)
	for i := range 80 {
		many = append(many, fmt.Sprintf("p%d", i))
	}
	if n := len(routing.Suggest("rpm", many)); n != routing.MaxSuggestions {
		t.Errorf("capped at %d", n)
	}
}

func TestComponentName(t *testing.T) {
	for _, c := range []struct {
		format string
		comp   core.Component
		want   string
	}{
		{"npm", core.Component{Namespace: "@contoso", Name: "ui"}, "@contoso/ui"},
		{"npm", core.Component{Namespace: "contoso", Name: "ui"}, "@contoso/ui"},
		{"maven", core.Component{Namespace: "com.northwind", Name: "utils"}, "com.northwind:utils"},
		{"docker", core.Component{Namespace: "team", Name: "app"}, "team/app"},
		{"nuget", core.Component{Name: "northwind.x"}, "northwind.x"},
		{"ansible", core.Component{Namespace: "northwind", Name: "tools"}, "northwind.tools"},
	} {
		if got := routing.ComponentName(c.format, &c.comp); got != c.want {
			t.Errorf("ComponentName(%s) = %q, want %q", c.format, got, c.want)
		}
	}
}

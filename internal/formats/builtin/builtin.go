// Package builtin lists the formats compiled into the hangar binary.
// Adding a format: create internal/formats/<name>, then add its New() here.
package builtin

import (
	"github.com/ismoilovdevml/hangar/internal/core"
	"github.com/ismoilovdevml/hangar/internal/formats"
	"github.com/ismoilovdevml/hangar/internal/formats/ansible"
	"github.com/ismoilovdevml/hangar/internal/formats/apk"
	"github.com/ismoilovdevml/hangar/internal/formats/apt"
	"github.com/ismoilovdevml/hangar/internal/formats/cargo"
	"github.com/ismoilovdevml/hangar/internal/formats/composer"
	"github.com/ismoilovdevml/hangar/internal/formats/conda"
	"github.com/ismoilovdevml/hangar/internal/formats/cran"
	"github.com/ismoilovdevml/hangar/internal/formats/docker"
	"github.com/ismoilovdevml/hangar/internal/formats/gomod"
	"github.com/ismoilovdevml/hangar/internal/formats/helm"
	"github.com/ismoilovdevml/hangar/internal/formats/huggingface"
	"github.com/ismoilovdevml/hangar/internal/formats/maven"
	"github.com/ismoilovdevml/hangar/internal/formats/mcp"
	"github.com/ismoilovdevml/hangar/internal/formats/mlflow"
	"github.com/ismoilovdevml/hangar/internal/formats/npm"
	"github.com/ismoilovdevml/hangar/internal/formats/nuget"
	"github.com/ismoilovdevml/hangar/internal/formats/pypi"
	"github.com/ismoilovdevml/hangar/internal/formats/raw"
	"github.com/ismoilovdevml/hangar/internal/formats/rpm"
	"github.com/ismoilovdevml/hangar/internal/formats/rubygems"
	"github.com/ismoilovdevml/hangar/internal/formats/terraform"
	"github.com/ismoilovdevml/hangar/internal/signing"
)

// Options carries server configuration for the formats that take any.
type Options struct {
	Docker docker.Options
	// Terraform signs archive URLs (see terraform.Options).
	Terraform terraform.Options
	// HuggingFace signs LFS upload URLs (see huggingface.Options).
	HuggingFace huggingface.Options
	// Signing provides the metadata signing keys of apk, apt and rpm repositories.
	Signing signing.Signer
}

// Formats returns a new instance of every built-in format with default options.
func Formats() []core.Format { return FormatsWith(Options{}) }

// FormatsWith returns a new instance of every built-in format configured by o.
func FormatsWith(o Options) []core.Format {
	return []core.Format{
		ansible.New(),
		apk.New(o.Signing),
		apt.New(o.Signing),
		cargo.New(),
		composer.New(),
		conda.New(),
		cran.New(),
		docker.NewWithOptions(o.Docker),
		gomod.New(),
		helm.New(),
		huggingface.NewWithOptions(o.HuggingFace),
		maven.New(),
		npm.New(),
		nuget.New(),
		rubygems.New(),
		mcp.New(),
		mlflow.New(),
		pypi.New(),
		raw.New(),
		rpm.New(o.Signing),
		terraform.NewWithOptions(o.Terraform),
	}
}

// Registry returns a registry with every built-in format.
func Registry() (*formats.Registry, error) { return RegistryWith(Options{}) }

// RegistryWith returns a registry with every built-in format configured by o.
func RegistryWith(o Options) (*formats.Registry, error) {
	return formats.NewRegistry(FormatsWith(o)...)
}

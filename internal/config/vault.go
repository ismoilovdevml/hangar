package config

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Vault reads settings from HashiCorp Vault (or OpenBao) when the server
// starts: the database URL, security.secret_key, S3 keys, the SMTP
// password, any setting. Unset Address: off.
type Vault struct {
	// Address of the Vault server, https://vault.example.com:8200.
	Address string `yaml:"address"`
	// Namespace (Vault Enterprise, HCP), sent as X-Vault-Namespace.
	Namespace string `yaml:"namespace"`
	// CAFile is a PEM bundle trusted for the server.
	CAFile string `yaml:"ca_file"`
	// AuthMethod is token (the default), approle or kubernetes.
	AuthMethod string `yaml:"auth_method"`
	// AuthMount is the auth method's path when not its default (approle,
	// kubernetes).
	AuthMount string `yaml:"auth_mount"`
	// Token (method token): from env or a secret file, or TokenFile.
	Token     string `yaml:"token"`
	TokenFile string `yaml:"token_file"`
	// RoleID and SecretID (or SecretIDFile) for approle; Role for
	// kubernetes, which signs in with the pod's service account token
	// (JWTFile, default /var/run/secrets/kubernetes.io/serviceaccount/token).
	RoleID       string `yaml:"role_id"`
	SecretID     string `yaml:"secret_id"`
	SecretIDFile string `yaml:"secret_id_file"`
	Role         string `yaml:"role"`
	JWTFile      string `yaml:"jwt_file"`
	// Secrets maps settings to Vault fields: database.url:
	// "secret/data/hangar#database_url" reads the field database_url of the
	// KV v2 secret hangar in the mount secret (KV v1: secret/hangar#...).
	Secrets map[string]string `yaml:"secrets"`
	// ReadAt is when ApplyVault last read the secrets (not a setting).
	ReadAt time.Time `yaml:"-"`
}

const defaultJWTFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// vaultTimeout bounds every request to Vault.
const vaultTimeout = 15 * time.Second

// ApplyVault reads cfg.Vault.Secrets from Vault into cfg.
func ApplyVault(ctx context.Context, cfg *Config) error {
	v := cfg.Vault
	if v.Address == "" {
		if len(v.Secrets) > 0 {
			return errors.New("vault.secrets: set vault.address")
		}
		return nil
	}
	if len(v.Secrets) == 0 {
		return errors.New("vault.secrets: name the settings to read from Vault")
	}
	fields := map[string]reflect.Value{}
	walkPath(reflect.ValueOf(cfg).Elem(), nil, func(path []string, val reflect.Value) {
		fields[strings.Join(path, ".")] = val
	})
	type ref struct{ setting, field string }
	byPath := map[string][]ref{}
	for setting, loc := range v.Secrets {
		if _, ok := fields[setting]; !ok || setting == "secrets_dir" || strings.HasPrefix(setting, "vault.") {
			return fmt.Errorf("vault.secrets: %s is not a setting Vault can provide (want a YAML path such as database.url)", setting)
		}
		p, field, ok := strings.Cut(loc, "#")
		p = strings.Trim(p, "/")
		if !ok || p == "" || field == "" {
			return fmt.Errorf("vault.secrets: %s: %q: want <path>#<field>, such as secret/data/hangar#database_url", setting, loc)
		}
		byPath[p] = append(byPath[p], ref{setting, field})
	}
	c, err := newVaultClient(v)
	if err != nil {
		return err
	}
	if err := c.login(ctx); err != nil {
		return err
	}
	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var errs []error
	for _, p := range paths {
		data, err := c.read(ctx, p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, r := range byPath[p] {
			raw, ok := data[r.field]
			if !ok {
				errs = append(errs, fmt.Errorf("vault: %s has no field %q (for %s)", p, r.field, r.setting))
				continue
			}
			s, ok := vaultString(raw)
			if !ok || s == "" {
				errs = append(errs, fmt.Errorf("vault: %s#%s (for %s) is empty or not a string", p, r.field, r.setting))
				continue
			}
			if err := setValue(fields[r.setting], s); err != nil {
				errs = append(errs, fmt.Errorf("vault: %s: %w", r.setting, err))
			}
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	cfg.Vault.ReadAt = time.Now()
	return nil
}

func vaultString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64, bool:
		return fmt.Sprint(x), true
	case map[string]any, []any:
		b, err := json.Marshal(x) // a map setting given as an object
		return string(b), err == nil
	}
	return "", false
}

type vaultClient struct {
	cfg   Vault
	base  *url.URL
	http  *http.Client
	token string
}

func newVaultClient(v Vault) (*vaultClient, error) {
	u, err := url.Parse(strings.TrimRight(v.Address, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return nil, fmt.Errorf("vault.address %q: want https://host:8200", v.Address)
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if v.CAFile != "" {
		pem, err := os.ReadFile(v.CAFile)
		if err != nil {
			return nil, fmt.Errorf("vault.ca_file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("vault.ca_file %s holds no PEM certificate", v.CAFile)
		}
		tc.RootCAs = pool
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tc
	return &vaultClient{cfg: v, base: u, http: &http.Client{Transport: tr, Timeout: vaultTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// login gets the token the reads are made with.
func (c *vaultClient) login(ctx context.Context) error {
	v := c.cfg
	switch v.AuthMethod {
	case "", "token":
		c.token = v.Token
		if c.token == "" && v.TokenFile != "" {
			t, err := readSecretFile(v.TokenFile)
			if err != nil {
				return fmt.Errorf("vault.token_file: %w", err)
			}
			c.token = t
		}
		if c.token == "" {
			return errors.New("vault: auth_method token needs vault.token (HANGAR_VAULT_TOKEN) or vault.token_file")
		}
		return nil
	case "approle":
		secretID := v.SecretID
		if secretID == "" && v.SecretIDFile != "" {
			s, err := readSecretFile(v.SecretIDFile)
			if err != nil {
				return fmt.Errorf("vault.secret_id_file: %w", err)
			}
			secretID = s
		}
		if v.RoleID == "" || secretID == "" {
			return errors.New("vault: auth_method approle needs vault.role_id and vault.secret_id (or secret_id_file)")
		}
		return c.authLogin(ctx, cmpOr(v.AuthMount, "approle"), map[string]string{"role_id": v.RoleID, "secret_id": secretID})
	case "kubernetes":
		if v.Role == "" {
			return errors.New("vault: auth_method kubernetes needs vault.role")
		}
		jwt, err := readSecretFile(cmpOr(v.JWTFile, defaultJWTFile))
		if err != nil {
			return fmt.Errorf("vault: the service account token: %w", err)
		}
		return c.authLogin(ctx, cmpOr(v.AuthMount, "kubernetes"), map[string]string{"role": v.Role, "jwt": jwt})
	}
	return fmt.Errorf("vault.auth_method %q: want token, approle or kubernetes", v.AuthMethod)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (c *vaultClient) authLogin(ctx context.Context, mount string, body map[string]string) error {
	b, _ := json.Marshal(body)
	var out struct {
		Auth *struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	if err := c.do(ctx, http.MethodPost, "auth/"+strings.Trim(mount, "/")+"/login", b, &out); err != nil {
		return fmt.Errorf("vault: sign-in with %s: %w", mount, err)
	}
	if out.Auth == nil || out.Auth.ClientToken == "" {
		return fmt.Errorf("vault: sign-in with %s returned no token", mount)
	}
	c.token = out.Auth.ClientToken
	return nil
}

// read returns the fields of the secret at p: KV v2 (data.data) or KV v1
// and other engines (data).
func (c *vaultClient) read(ctx context.Context, p string) (map[string]any, error) {
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, p, nil, &out); err != nil {
		if strings.Contains(err.Error(), "404") && !strings.Contains(p, "/data/") {
			return nil, fmt.Errorf("vault: read %s: %w (a KV v2 secret is read at <mount>/data/<path>)", p, err)
		}
		return nil, fmt.Errorf("vault: read %s: %w", p, err)
	}
	if inner, ok := out.Data["data"].(map[string]any); ok {
		if _, v2 := out.Data["metadata"]; v2 {
			return inner, nil
		}
	}
	if out.Data == nil {
		return nil, fmt.Errorf("vault: %s holds no data", p)
	}
	return out.Data, nil
}

func (c *vaultClient) do(ctx context.Context, method, p string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, vaultTimeout)
	defer cancel()
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/" + p
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("X-Vault-Token", c.token)
	}
	if c.cfg.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", c.cfg.Namespace)
	}
	req.Header.Set("X-Vault-Request", "true")
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := strings.Join(e.Errors, "; ")
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	return json.Unmarshal(raw, out)
}

package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/auth"
	"github.com/ismoilovdevml/hangar/internal/core"
)

// SCIM 2.0 service provider (RFC 7643, 7644) at /api/v1/scim/v2: Users and
// Groups, with the filters, PATCH forms and discovery documents Microsoft
// Entra ID and Okta use. Calls carry a Hangar token (Authorization: Bearer)
// of an account that administers users; SCIM must be on (Settings → Sign-in).

const (
	scimUserSchema  = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimGroupSchema = "urn:ietf:params:scim:schemas:core:2.0:Group"
	scimListSchema  = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"
	scimPatchSchema = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	scimContentType = "application/scim+json"
	scimMaxPage     = 200
)

func (h *handler) registerSCIM(r chi.Router) {
	r.Get("/scim/v2/ServiceProviderConfig", h.scimServiceProviderConfig)
	r.Get("/scim/v2/ResourceTypes", h.scimResourceTypes)
	r.Get("/scim/v2/Schemas", h.scimSchemas)
	r.Get("/scim/v2/Users", h.scimListUsers)
	r.Post("/scim/v2/Users", h.scimCreateUser)
	r.Get("/scim/v2/Users/{id}", h.scimGetUser)
	r.Put("/scim/v2/Users/{id}", h.scimReplaceUser)
	r.Patch("/scim/v2/Users/{id}", h.scimPatchUser)
	r.Delete("/scim/v2/Users/{id}", h.scimDeleteUser)
	r.Get("/scim/v2/Groups", h.scimListGroups)
	r.Post("/scim/v2/Groups", h.scimCreateGroup)
	r.Get("/scim/v2/Groups/{id}", h.scimGetGroup)
	r.Put("/scim/v2/Groups/{id}", h.scimReplaceGroup)
	r.Patch("/scim/v2/Groups/{id}", h.scimPatchGroup)
	r.Delete("/scim/v2/Groups/{id}", h.scimDeleteGroup)
}

func (h *handler) scimBase() string {
	return strings.TrimSuffix(h.opts.BaseURL, "/") + "/api/v1/scim/v2"
}

func scimJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", scimContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// scimError answers with the SCIM error document.
func (h *handler) scimError(w http.ResponseWriter, r *http.Request, err error) {
	status := core.HTTPStatus(err)
	body := map[string]any{"schemas": []string{scimErrorSchema}, "status": strconv.Itoa(status), "detail": err.Error()}
	switch {
	case status == http.StatusConflict:
		body["scimType"] = "uniqueness"
	case status == http.StatusBadRequest:
		body["scimType"] = "invalidValue"
	case status >= 500:
		h.log.ErrorContext(r.Context(), "scim request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		body["detail"] = "internal error"
	}
	scimJSON(w, status, body)
}

func scimDecode(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		return fmt.Errorf("the body is not SCIM JSON: %w: %w", err, core.ErrInvalid)
	}
	return nil
}

// ---------------------------------------------------------------- users

type scimName struct {
	Formatted  string `json:"formatted,omitempty"`
	GivenName  string `json:"givenName,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
}

type scimValue struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
	Ref     string `json:"$ref,omitempty"`
}

type scimUserDoc struct {
	Schemas     []string    `json:"schemas,omitempty"`
	ID          string      `json:"id,omitempty"`
	ExternalID  string      `json:"externalId,omitempty"`
	UserName    string      `json:"userName"`
	DisplayName string      `json:"displayName,omitempty"`
	Name        *scimName   `json:"name,omitempty"`
	Emails      []scimValue `json:"emails,omitempty"`
	Active      *bool       `json:"active,omitempty"`
	Groups      []scimValue `json:"groups,omitempty"`
	Meta        *scimMeta   `json:"meta,omitempty"`
}

type scimMeta struct {
	ResourceType string    `json:"resourceType"`
	Created      time.Time `json:"created"`
	LastModified time.Time `json:"lastModified"`
	Location     string    `json:"location"`
}

func (h *handler) scimUserOut(u *auth.SCIMUser) scimUserDoc {
	active := !u.Disabled
	d := scimUserDoc{Schemas: []string{scimUserSchema}, ID: u.ID, ExternalID: u.ExternalID, UserName: u.Username,
		DisplayName: u.DisplayName, Active: &active,
		Meta: &scimMeta{ResourceType: "User", Created: u.CreatedAt, LastModified: u.UpdatedAt, Location: h.scimBase() + "/Users/" + u.ID}}
	if u.DisplayName != "" {
		d.Name = &scimName{Formatted: u.DisplayName}
	}
	if u.Email != "" {
		d.Emails = []scimValue{{Value: u.Email, Type: "work", Primary: true}}
	}
	for _, g := range u.Groups {
		d.Groups = append(d.Groups, scimValue{Value: g.ID, Display: g.DisplayName, Ref: h.scimBase() + "/Groups/" + g.ID})
	}
	return d
}

// input turns a SCIM user into Hangar's fields: the primary (or first)
// email, displayName or the name parts.
func (d scimUserDoc) input() auth.SCIMUserInput {
	in := auth.SCIMUserInput{Username: strings.TrimSpace(d.UserName), ExternalID: d.ExternalID, Active: d.Active == nil || *d.Active}
	in.DisplayName = d.DisplayName
	if in.DisplayName == "" && d.Name != nil {
		in.DisplayName = d.Name.Formatted
		if in.DisplayName == "" {
			in.DisplayName = strings.TrimSpace(d.Name.GivenName + " " + d.Name.FamilyName)
		}
	}
	for i, e := range d.Emails {
		if e.Primary || i == 0 {
			in.Email = e.Value
		}
		if e.Primary {
			break
		}
	}
	return in
}

// scimFilterRE matches the equality filters identity providers send:
// userName eq "x", externalId eq "x", displayName eq "x".
var scimFilterRE = regexp.MustCompile(`^\s*(userName|externalId|displayName|id)\s+eq\s+"((?:[^"\\]|\\.)*)"\s*$`)

func scimFilter(r *http.Request) (attr, value string, err error) {
	f := r.URL.Query().Get("filter")
	if f == "" {
		return "", "", nil
	}
	m := scimFilterRE.FindStringSubmatch(f)
	if m == nil {
		return "", "", fmt.Errorf("filter %q: Hangar takes userName, externalId, displayName or id eq \"value\": %w", f, core.ErrInvalid)
	}
	return m[1], strings.ReplaceAll(strings.ReplaceAll(m[2], `\"`, `"`), `\\`, `\`), nil
}

// scimPage reads startIndex (1-based) and count.
func scimPage(r *http.Request) (offset, limit int) {
	start, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
	count, err := strconv.Atoi(r.URL.Query().Get("count"))
	if start < 1 {
		start = 1
	}
	if err != nil || count < 0 || count > scimMaxPage {
		count = scimMaxPage
	}
	return start - 1, count
}

func scimList(w http.ResponseWriter, total, offset int, items []any) {
	scimJSON(w, http.StatusOK, map[string]any{"schemas": []string{scimListSchema}, "totalResults": total,
		"startIndex": offset + 1, "itemsPerPage": len(items), "Resources": items})
}

func (h *handler) scimListUsers(w http.ResponseWriter, r *http.Request) {
	attr, value, err := scimFilter(r)
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	offset, limit := scimPage(r)
	if attr == "id" || attr == "displayName" {
		var items []any
		total := 0
		if attr == "id" {
			if u, err := h.svc.SCIMGetUser(r.Context(), value); err == nil {
				items, total = []any{h.scimUserOut(u)}, 1
			} else if !errors.Is(err, core.ErrNotFound) {
				h.scimError(w, r, err)
				return
			}
		}
		scimList(w, total, offset, nonNilAny(items))
		return
	}
	var userName, externalID string
	if attr == "userName" {
		userName = value
	} else {
		externalID = value
	}
	if attr != "" && value == "" {
		scimList(w, 0, offset, []any{})
		return
	}
	users, total, err := h.svc.SCIMUsers(r.Context(), userName, externalID, offset, limit)
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	items := make([]any, 0, len(users))
	for i := range users {
		items = append(items, h.scimUserOut(&users[i]))
	}
	scimList(w, total, offset, items)
}

func nonNilAny(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

func (h *handler) scimCreateUser(w http.ResponseWriter, r *http.Request) {
	var d scimUserDoc
	if err := scimDecode(r, &d); err != nil {
		h.scimError(w, r, err)
		return
	}
	u, err := h.svc.SCIMCreateUser(r.Context(), d.input())
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusCreated, h.scimUserOut(u))
}

func (h *handler) scimGetUser(w http.ResponseWriter, r *http.Request) {
	u, err := h.svc.SCIMGetUser(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusOK, h.scimUserOut(u))
}

func (h *handler) scimReplaceUser(w http.ResponseWriter, r *http.Request) {
	var d scimUserDoc
	if err := scimDecode(r, &d); err != nil {
		h.scimError(w, r, err)
		return
	}
	in := d.input()
	u, err := h.svc.SCIMPatchUser(r.Context(), chi.URLParam(r, "id"), &in.Username, &in.DisplayName, &in.Email, &in.ExternalID, &in.Active)
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusOK, h.scimUserOut(u))
}

type scimPatch struct {
	Operations []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	} `json:"Operations"`
}

// scimBool reads a boolean that identity providers send as true, "true"
// or "True".
func scimBool(raw json.RawMessage) (bool, error) {
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(s) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("%s is not a boolean: %w", raw, core.ErrInvalid)
}

func scimString(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%s is not a string: %w", raw, core.ErrInvalid)
	}
	return s, nil
}

func (h *handler) scimPatchUser(w http.ResponseWriter, r *http.Request) {
	var p scimPatch
	if err := scimDecode(r, &p); err != nil {
		h.scimError(w, r, err)
		return
	}
	var username, displayName, email, externalID *string
	var active *bool
	set := func(path string, raw json.RawMessage) error {
		path = strings.ToLower(path)
		switch {
		case path == "active":
			b, err := scimBool(raw)
			active = &b
			return err
		case path == "username":
			s, err := scimString(raw)
			username = &s
			return err
		case path == "displayname" || path == "name.formatted":
			s, err := scimString(raw)
			displayName = &s
			return err
		case path == "externalid":
			s, err := scimString(raw)
			externalID = &s
			return err
		case strings.HasPrefix(path, "emails"):
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				email = &s
				return nil
			}
			var list []scimValue
			if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
				return fmt.Errorf("emails: %s: %w", raw, core.ErrInvalid)
			}
			email = &list[0].Value
			return nil
		}
		return nil // attributes Hangar does not keep (name parts, title, ...) are accepted and ignored
	}
	for _, op := range p.Operations {
		switch strings.ToLower(op.Op) {
		case "replace", "add":
			if op.Path == "" {
				var obj map[string]json.RawMessage
				if err := json.Unmarshal(op.Value, &obj); err != nil {
					h.scimError(w, r, fmt.Errorf("an operation without a path needs an object value: %w", core.ErrInvalid))
					return
				}
				for k, v := range obj {
					if err := set(k, v); err != nil {
						h.scimError(w, r, err)
						return
					}
				}
				continue
			}
			if err := set(op.Path, op.Value); err != nil {
				h.scimError(w, r, err)
				return
			}
		case "remove":
			if strings.EqualFold(op.Path, "externalId") {
				empty := ""
				externalID = &empty
			}
		default:
			h.scimError(w, r, fmt.Errorf("op %q: want add, replace or remove: %w", op.Op, core.ErrInvalid))
			return
		}
	}
	u, err := h.svc.SCIMPatchUser(r.Context(), chi.URLParam(r, "id"), username, displayName, email, externalID, active)
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusOK, h.scimUserOut(u))
}

func (h *handler) scimDeleteUser(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.SCIMDeleteUser(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.scimError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- groups

type scimGroupDoc struct {
	Schemas     []string    `json:"schemas,omitempty"`
	ID          string      `json:"id,omitempty"`
	ExternalID  string      `json:"externalId,omitempty"`
	DisplayName string      `json:"displayName"`
	Members     []scimValue `json:"members,omitempty"`
	Meta        *scimMeta   `json:"meta,omitempty"`
}

func (h *handler) scimGroupOut(g *auth.SCIMGroup) scimGroupDoc {
	d := scimGroupDoc{Schemas: []string{scimGroupSchema}, ID: g.ID, ExternalID: g.ExternalID, DisplayName: g.DisplayName,
		Meta: &scimMeta{ResourceType: "Group", Created: g.CreatedAt, LastModified: g.UpdatedAt, Location: h.scimBase() + "/Groups/" + g.ID}}
	for _, m := range g.Members {
		d.Members = append(d.Members, scimValue{Value: m.ID, Display: m.Username, Ref: h.scimBase() + "/Users/" + m.ID})
	}
	return d
}

func memberIDs(vs []scimValue) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Value)
	}
	return out
}

func (h *handler) scimListGroups(w http.ResponseWriter, r *http.Request) {
	attr, value, err := scimFilter(r)
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	offset, limit := scimPage(r)
	// Members are left out when the provider asks so (Entra ID lists groups
	// with excludedAttributes=members).
	members := !strings.Contains(r.URL.Query().Get("excludedAttributes"), "members")
	if attr == "id" {
		var items []any
		if g, err := h.svc.SCIMGetGroup(r.Context(), value); err == nil {
			items = []any{h.scimGroupOut(g)}
		} else if !errors.Is(err, core.ErrNotFound) {
			h.scimError(w, r, err)
			return
		}
		scimList(w, len(items), offset, nonNilAny(items))
		return
	}
	if attr != "" && attr != "displayName" {
		scimList(w, 0, offset, []any{})
		return
	}
	groups, total, err := h.svc.SCIMGroups(r.Context(), value, offset, limit, members)
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	items := make([]any, 0, len(groups))
	for i := range groups {
		items = append(items, h.scimGroupOut(&groups[i]))
	}
	scimList(w, total, offset, items)
}

func (h *handler) scimCreateGroup(w http.ResponseWriter, r *http.Request) {
	var d scimGroupDoc
	if err := scimDecode(r, &d); err != nil {
		h.scimError(w, r, err)
		return
	}
	g, err := h.svc.SCIMCreateGroup(r.Context(), d.DisplayName, d.ExternalID, memberIDs(d.Members))
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusCreated, h.scimGroupOut(g))
}

func (h *handler) scimGetGroup(w http.ResponseWriter, r *http.Request) {
	g, err := h.svc.SCIMGetGroup(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusOK, h.scimGroupOut(g))
}

func (h *handler) scimReplaceGroup(w http.ResponseWriter, r *http.Request) {
	var d scimGroupDoc
	if err := scimDecode(r, &d); err != nil {
		h.scimError(w, r, err)
		return
	}
	members := memberIDs(d.Members)
	g, err := h.svc.SCIMUpdateGroup(r.Context(), chi.URLParam(r, "id"),
		auth.SCIMGroupChange{DisplayName: &d.DisplayName, ExternalID: &d.ExternalID, SetMembers: &members})
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusOK, h.scimGroupOut(g))
}

// memberPathRE matches members[value eq "<id>"], the path Entra ID and Okta
// remove one member with.
var memberPathRE = regexp.MustCompile(`(?i)^members\[\s*value\s+eq\s+"([^"]+)"\s*\]$`)

func (h *handler) scimPatchGroup(w http.ResponseWriter, r *http.Request) {
	var p scimPatch
	if err := scimDecode(r, &p); err != nil {
		h.scimError(w, r, err)
		return
	}
	var ch auth.SCIMGroupChange
	values := func(raw json.RawMessage) ([]string, error) {
		var list []scimValue
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("members: %s: %w", raw, core.ErrInvalid)
		}
		return memberIDs(list), nil
	}
	for _, op := range p.Operations {
		path := strings.ToLower(op.Path)
		switch o := strings.ToLower(op.Op); {
		case (o == "add" || o == "replace") && path == "members":
			ids, err := values(op.Value)
			if err != nil {
				h.scimError(w, r, err)
				return
			}
			if o == "add" {
				ch.Add = append(ch.Add, ids...)
			} else {
				ch.SetMembers = &ids
			}
		case o == "remove" && path == "members":
			if len(op.Value) == 0 || string(op.Value) == "null" {
				empty := []string{}
				ch.SetMembers = &empty
				continue
			}
			ids, err := values(op.Value)
			if err != nil {
				h.scimError(w, r, err)
				return
			}
			ch.Remove = append(ch.Remove, ids...)
		case o == "remove" && memberPathRE.MatchString(op.Path):
			ch.Remove = append(ch.Remove, memberPathRE.FindStringSubmatch(op.Path)[1])
		case (o == "replace" || o == "add") && (path == "displayname" || path == "externalid"):
			s, err := scimString(op.Value)
			if err != nil {
				h.scimError(w, r, err)
				return
			}
			if path == "displayname" {
				ch.DisplayName = &s
			} else {
				ch.ExternalID = &s
			}
		case o == "replace" && path == "":
			var obj struct {
				DisplayName *string     `json:"displayName"`
				ExternalID  *string     `json:"externalId"`
				Members     []scimValue `json:"members"`
			}
			if err := json.Unmarshal(op.Value, &obj); err != nil {
				h.scimError(w, r, fmt.Errorf("an operation without a path needs an object value: %w", core.ErrInvalid))
				return
			}
			ch.DisplayName, ch.ExternalID = obj.DisplayName, obj.ExternalID
			if obj.Members != nil {
				ids := memberIDs(obj.Members)
				ch.SetMembers = &ids
			}
		default:
			h.scimError(w, r, fmt.Errorf("operation %s %q is not supported on groups: %w", op.Op, op.Path, core.ErrInvalid))
			return
		}
	}
	g, err := h.svc.SCIMUpdateGroup(r.Context(), chi.URLParam(r, "id"), ch)
	if err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusOK, h.scimGroupOut(g))
}

func (h *handler) scimDeleteGroup(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.SCIMDeleteGroup(r.Context(), chi.URLParam(r, "id")); err != nil {
		h.scimError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- discovery

// scimDiscovery serves a discovery document to callers SCIM is open to.
func (h *handler) scimDiscovery(w http.ResponseWriter, r *http.Request, doc any) {
	if !h.svc.SCIM().Enabled {
		h.scimError(w, r, fmt.Errorf("SCIM provisioning is off: %w", core.ErrNotFound))
		return
	}
	if err := h.svc.Authorizer().Authorize(r.Context(), core.PrincipalFrom(r.Context()), core.ActionAdmin, core.SystemResource(core.SystemUsers)); err != nil {
		h.scimError(w, r, err)
		return
	}
	scimJSON(w, http.StatusOK, doc)
}

func (h *handler) scimServiceProviderConfig(w http.ResponseWriter, r *http.Request) {
	h.scimDiscovery(w, r, map[string]any{
		"schemas":          []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"documentationUri": "https://github.com/ismoilovdevml/hangar/blob/main/docs/guides/sso.md#scim-20-provisioning",
		"patch":            map[string]bool{"supported": true},
		"bulk":             map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":           map[string]any{"supported": true, "maxResults": scimMaxPage},
		"changePassword":   map[string]bool{"supported": false},
		"sort":             map[string]bool{"supported": false},
		"etag":             map[string]bool{"supported": false},
		"authenticationSchemes": []map[string]any{{"type": "oauthbearertoken", "name": "Hangar token",
			"description": "A Hangar access token of an account that administers users (Authorization: Bearer)", "primary": true}},
	})
}

func (h *handler) scimResourceTypes(w http.ResponseWriter, r *http.Request) {
	rt := func(name, endpoint, schema string) map[string]any {
		return map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"}, "id": name, "name": name,
			"endpoint": endpoint, "schema": schema, "meta": map[string]string{"resourceType": "ResourceType", "location": h.scimBase() + "/ResourceTypes/" + name}}
	}
	h.scimDiscovery(w, r, map[string]any{"schemas": []string{scimListSchema}, "totalResults": 2, "startIndex": 1, "itemsPerPage": 2,
		"Resources": []any{rt("User", "/Users", scimUserSchema), rt("Group", "/Groups", scimGroupSchema)}})
}

func (h *handler) scimSchemas(w http.ResponseWriter, r *http.Request) {
	attr := func(name, typ string, multi, required bool) map[string]any {
		return map[string]any{"name": name, "type": typ, "multiValued": multi, "required": required, "mutability": "readWrite",
			"returned": "default", "uniqueness": "none", "caseExact": false}
	}
	user := map[string]any{"id": scimUserSchema, "name": "User", "attributes": []any{
		attr("userName", "string", false, true), attr("displayName", "string", false, false), attr("name", "complex", false, false),
		attr("emails", "complex", true, false), attr("active", "boolean", false, false), attr("externalId", "string", false, false)}}
	group := map[string]any{"id": scimGroupSchema, "name": "Group", "attributes": []any{
		attr("displayName", "string", false, true), attr("members", "complex", true, false), attr("externalId", "string", false, false)}}
	h.scimDiscovery(w, r, map[string]any{"schemas": []string{scimListSchema}, "totalResults": 2, "startIndex": 1, "itemsPerPage": 2,
		"Resources": []any{user, group}})
}

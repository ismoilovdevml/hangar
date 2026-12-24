package httpapi

import (
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/core"
)

// ---------------------------------------------------------------- /me/mfa

// mfaCode is schema MFACode.
type mfaCode struct {
	Code string `json:"code"`
}

// mfaDisable is schema MFADisable.
type mfaDisable struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

// recoveryCodes is schema RecoveryCodes.
type recoveryCodes struct {
	RecoveryCodes []string `json:"recovery_codes"`
}

// serverHost names this server in authenticator apps: the host of
// server.base_url, else the host the request came to.
func (h *handler) serverHost(r *http.Request) string {
	if u, err := url.Parse(h.opts.BaseURL); err == nil && u.Host != "" {
		return u.Host
	}
	if host := core.RequestInfoFrom(r.Context()).Host; host != "" {
		return host
	}
	return r.Host
}

func (h *handler) startTOTP(w http.ResponseWriter, r *http.Request) {
	setup, err := h.svc.StartTOTP(r.Context(), h.serverHost(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, setup)
}

// confirmTOTP turns the pending secret on. Like a password change, the
// session making the request gets a new id and the others end.
func (h *handler) confirmTOTP(w http.ResponseWriter, r *http.Request) {
	var in mfaCode
	if err := decode(w, r, &in); err != nil {
		h.writeError(w, r, err)
		return
	}
	if in.Code == "" {
		writeErrorBody(w, http.StatusBadRequest, "invalid_argument", "code is required", 0)
		return
	}
	codes, err := h.svc.ConfirmTOTP(r.Context(), in.Code, currentSessionID(r))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	if ra := authFrom(r.Context()); ra != nil && ra.session != nil {
		if _, err := h.startSession(w, r, core.PrincipalFrom(r.Context()), ra.session.Remember); err != nil {
			h.writeError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, recoveryCodes{RecoveryCodes: codes})
}

func (h *handler) newRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	var in mfaCode
	if err := decode(w, r, &in); err != nil {
		h.writeError(w, r, err)
		return
	}
	if in.Code == "" {
		writeErrorBody(w, http.StatusBadRequest, "invalid_argument", "code is required", 0)
		return
	}
	codes, err := h.svc.RegenerateRecoveryCodes(r.Context(), in.Code)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, recoveryCodes{RecoveryCodes: codes})
}

func (h *handler) disableMFA(w http.ResponseWriter, r *http.Request) {
	var in mfaDisable
	if err := decode(w, r, &in); err != nil {
		h.writeError(w, r, err)
		return
	}
	if in.Password == "" || in.Code == "" {
		writeErrorBody(w, http.StatusBadRequest, "invalid_argument", "password and code are required", 0)
		return
	}
	if err := h.svc.DisableMFA(r.Context(), in.Password, in.Code); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------- /users/{id}/mfa

func (h *handler) resetUserMFA(w http.ResponseWriter, r *http.Request) {
	u, err := h.svc.ResetMFA(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toMember(u, h.svc.Now()))
}

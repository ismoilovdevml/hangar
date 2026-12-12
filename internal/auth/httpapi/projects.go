package httpapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ismoilovdevml/hangar/internal/auth"
)

func (h *handler) registerProjects(r chi.Router) {
	r.Get("/projects", h.listProjects)
	r.Post("/projects", h.createProject)
	r.Get("/projects/{name}", h.getProject)
	r.Put("/projects/{name}", h.updateProject)
	r.Delete("/projects/{name}", h.deleteProject)
	r.Get("/projects/{name}/members", h.listProjectMembers)
	r.Put("/projects/{name}/members/{username}", h.setProjectMember)
	r.Delete("/projects/{name}/members/{username}", h.removeProjectMember)
}

func (h *handler) listProjects(w http.ResponseWriter, r *http.Request) {
	out, err := h.svc.ListProjects(r.Context())
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (h *handler) createProject(w http.ResponseWriter, r *http.Request) {
	var in auth.ProjectInput
	if err := decode(w, r, &in); err != nil {
		h.writeError(w, r, err)
		return
	}
	p, err := h.svc.CreateProject(r.Context(), in)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (h *handler) getProject(w http.ResponseWriter, r *http.Request) {
	p, err := h.svc.GetProject(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *handler) updateProject(w http.ResponseWriter, r *http.Request) {
	var in auth.ProjectInput
	if err := decode(w, r, &in); err != nil {
		h.writeError(w, r, err)
		return
	}
	p, err := h.svc.UpdateProject(r.Context(), chi.URLParam(r, "name"), in)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (h *handler) deleteProject(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteProject(r.Context(), chi.URLParam(r, "name")); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) listProjectMembers(w http.ResponseWriter, r *http.Request) {
	out, err := h.svc.ProjectMembers(r.Context(), chi.URLParam(r, "name"))
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (h *handler) setProjectMember(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Role string `json:"role"`
	}
	if err := decode(w, r, &in); err != nil {
		h.writeError(w, r, err)
		return
	}
	m, err := h.svc.SetProjectMember(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "username"), in.Role)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *handler) removeProjectMember(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.RemoveProjectMember(r.Context(), chi.URLParam(r, "name"), chi.URLParam(r, "username")); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

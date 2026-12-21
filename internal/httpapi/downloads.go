package httpapi

import (
	"net/http"

	"camoucat.local/server/internal/domain"
)

type downloadLinkInput struct {
	DownloadURL string `json:"download_url"`
	DocsURL     string `json:"docs_url"`
}

func (a *API) downloadRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/download-links", a.listDownloadLinks)
	mux.HandleFunc("PUT /api/v1/download-links/{slot}", a.updateDownloadLink)
}

func (a *API) listDownloadLinks(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListDownloadLinks(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) updateDownloadLink(w http.ResponseWriter, r *http.Request) {
	slot := r.PathValue("slot")
	if slot != "runner" && slot != "bypass" {
		writeError(w, http.StatusNotFound, "not_found", "download slot not found")
		return
	}
	var in downloadLinkInput
	if !decode(w, r, &in) {
		return
	}
	link, err := domain.ValidateDownloadLink(domain.DownloadLink{
		Slot:        slot,
		DownloadURL: in.DownloadURL,
		DocsURL:     in.DocsURL,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_download_link", err.Error())
		return
	}
	updated, err := a.store.UpdateDownloadLink(r.Context(), link)
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

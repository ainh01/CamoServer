package httpapi

import (
	"context"
	"net/http"

	"camoucat.local/server/internal/mailedu"
	"camoucat.local/server/internal/store"
)

func fetchMaileduProfile(ctx context.Context) (username string, money float64, err error) {
	return mailedu.New().Profile(ctx)
}

func (a *API) masterboard(route string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		username, money, err := fetchMaileduProfile(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, "mailedu_unavailable", "could not load Mailedu profile: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"username": username,
			"money":    money,
		})
	}
}

type masterboardSettingsInput struct {
	AutoBuyBelow  *int  `json:"auto_buy_below"`
	AutoRegBelow  *int  `json:"auto_reg_below"`
	Phase3Target  *int  `json:"phase3_target"`
	CostOptimized *bool `json:"cost_optimized"`
}

func (a *API) masterboardSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := a.store.MasterboardSettings(r.Context())
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (a *API) updateMasterboardSettings(w http.ResponseWriter, r *http.Request) {
	var in masterboardSettingsInput
	if !decode(w, r, &in) {
		return
	}
	if in.AutoBuyBelow == nil || in.AutoRegBelow == nil || in.Phase3Target == nil || in.CostOptimized == nil {
		writeError(w, http.StatusBadRequest, "invalid_settings", "auto_buy_below, auto_reg_below, phase3_target and cost_optimized are required")
		return
	}
	if *in.AutoBuyBelow < 0 || *in.AutoRegBelow < 0 || *in.Phase3Target < 0 {
		writeError(w, http.StatusBadRequest, "invalid_settings", "auto_buy_below, auto_reg_below and phase3_target must not be negative")
		return
	}
	settings, err := a.store.UpdateMasterboardSettings(r.Context(), store.MasterboardSettings{
		AutoBuyBelow:  *in.AutoBuyBelow,
		AutoRegBelow:  *in.AutoRegBelow,
		Phase3Target:  *in.Phase3Target,
		CostOptimized: *in.CostOptimized,
	})
	if err != nil {
		storeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

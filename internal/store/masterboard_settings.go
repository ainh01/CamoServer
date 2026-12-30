package store

import (
	"context"
)

type MasterboardSettings struct {
	AutoBuyBelow  int  `json:"auto_buy_below"`
	AutoRegBelow  int  `json:"auto_reg_below"`
	Phase3Target  int  `json:"phase3_target"`
	CostOptimized bool `json:"cost_optimized"`
}

func (s *Store) MasterboardSettings(ctx context.Context) (MasterboardSettings, error) {
	var settings MasterboardSettings
	err := s.DB.QueryRow(ctx, `SELECT auto_buy_below,auto_reg_below,phase3_target,cost_optimized FROM masterboard_settings WHERE id=true`).Scan(&settings.AutoBuyBelow, &settings.AutoRegBelow, &settings.Phase3Target, &settings.CostOptimized)
	return settings, err
}

func (s *Store) UpdateMasterboardSettings(ctx context.Context, settings MasterboardSettings) (MasterboardSettings, error) {
	err := s.DB.QueryRow(ctx, `UPDATE masterboard_settings SET auto_buy_below=$1,auto_reg_below=$2,phase3_target=$3,cost_optimized=$4,updated_at=now() WHERE id=true RETURNING auto_buy_below,auto_reg_below,phase3_target,cost_optimized`, settings.AutoBuyBelow, settings.AutoRegBelow, settings.Phase3Target, settings.CostOptimized).Scan(&settings.AutoBuyBelow, &settings.AutoRegBelow, &settings.Phase3Target, &settings.CostOptimized)
	return settings, err
}

package store

import (
	"context"

	"camoucat.local/server/internal/domain"
	"github.com/jackc/pgx/v5"
)

const downloadLinkColumns = `slot,download_url,docs_url,updated_at`

func scanDownloadLink(row pgx.Row) (domain.DownloadLink, error) {
	var link domain.DownloadLink
	err := row.Scan(&link.Slot, &link.DownloadURL, &link.DocsURL, &link.UpdatedAt)
	return link, isNotFound(err)
}

func (s *Store) ListDownloadLinks(ctx context.Context) ([]domain.DownloadLink, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+downloadLinkColumns+` FROM download_links
		ORDER BY CASE slot WHEN 'runner' THEN 1 WHEN 'bypass' THEN 2 ELSE 3 END`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.DownloadLink
	for rows.Next() {
		link, err := scanDownloadLink(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, link)
	}
	return result, rows.Err()
}

func (s *Store) UpdateDownloadLink(ctx context.Context, link domain.DownloadLink) (domain.DownloadLink, error) {
	return scanDownloadLink(s.DB.QueryRow(ctx, `UPDATE download_links
		SET download_url=$2, docs_url=$3, updated_at=now()
		WHERE slot=$1
		RETURNING `+downloadLinkColumns, link.Slot, link.DownloadURL, link.DocsURL))
}

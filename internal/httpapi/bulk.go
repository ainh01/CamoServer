package httpapi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"camoucat.local/server/internal/domain"
)

const bulkBatchSize = 5000
const bulkMaxErrors = 100

type bulkResult struct {
	Applied int                  `json:"applied"`
	Invalid int                  `json:"invalid"`
	Errors  []domain.ImportError `json:"errors"`
}

func (a *API) bulkGoogleText(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="google-accounts.txt"`)
	out := bufio.NewWriterSize(w, 64*1024)
	err := a.store.EachGoogle(r.Context(), func(g domain.GoogleAccount) error {
		_, err := fmt.Fprintf(out, "%s|%s|%s\n", g.Email, g.Password, g.LoginURL)
		return err
	})
	if err != nil {
		// Headers are already sent; close the stream and let the client see the truncation.
		return
	}
	_ = out.Flush()
}

func (a *API) bulkProxyText(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="proxies.txt"`)
	out := bufio.NewWriterSize(w, 64*1024)
	err := a.store.EachProxy(r.Context(), func(p domain.Proxy) error {
		u := url.URL{Scheme: p.Scheme, Host: net.JoinHostPort(p.Host, strconv.Itoa(p.Port))}
		if p.Username != nil {
			if p.Password != nil {
				u.User = url.UserPassword(*p.Username, *p.Password)
			} else {
				u.User = url.User(*p.Username)
			}
		}
		_, err := fmt.Fprintln(out, u.String())
		return err
	})
	if err != nil {
		return
	}
	_ = out.Flush()
}

func (a *API) bulkRobloxText(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state != "" && state != "persistent" && state != "harvested" {
		writeError(w, http.StatusBadRequest, "invalid_state", "state must be persistent or harvested")
		return
	}
	archive := r.URL.Query().Get("archive") == "true"
	archived := r.URL.Query().Get("archived") == "true"
	if archive && archived {
		writeError(w, http.StatusBadRequest, "invalid_query", "archive and archived cannot be used together")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="roblox-accounts.txt"`)
	out := bufio.NewWriterSize(w, 64*1024)
	write := func(item domain.RobloxAccount) error {
		if item.Username == nil {
			return nil
		}
		if item.HarvestText != nil {
			_, err := fmt.Fprintln(out, *item.HarvestText)
			return err
		}
		password := ""
		if item.Password != nil {
			password = *item.Password
		}
		_, err := fmt.Fprintf(out, "%s:%s:%s\n", *item.Username, password, item.Cookie)
		return err
	}
	var err error
	switch {
	case archive:
		_, err = a.store.TakeRoblox(r.Context(), state, write)
	case archived:
		err = a.store.EachRobloxArchived(r.Context(), state, write)
	default:
		err = a.store.EachRoblox(r.Context(), state, write)
	}
	if err != nil {
		return
	}
	_ = out.Flush()
}

func (a *API) bulkGoogle(w http.ResponseWriter, r *http.Request) {
	result := bulkResult{Errors: []domain.ImportError{}}
	batch := map[string]domain.GoogleAccount{}
	var applied int64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		items := make([]domain.GoogleAccount, 0, len(batch))
		for _, item := range batch {
			items = append(items, item)
		}
		n, err := a.store.UpsertGoogleBatch(r.Context(), items)
		if err != nil {
			return err
		}
		applied += n
		batch = map[string]domain.GoogleAccount{}
		return nil
	}
	err := bulkLines(r, func(lineNo int, line string) error {
		if strings.TrimSpace(line) == "" {
			return nil
		}
		item, err := domain.ParseGoogleLine(line)
		if err != nil {
			result.Invalid++
			if len(result.Errors) < bulkMaxErrors {
				result.Errors = append(result.Errors, domain.ImportError{Line: lineNo, Message: err.Error()})
			}
			return nil
		}
		batch[strings.ToLower(item.Email)] = item
		if len(batch) >= bulkBatchSize {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	if err != nil {
		a.bulkFailure(w, applied, result, err)
		return
	}
	result.Applied = int(applied)
	writeJSON(w, http.StatusOK, result)
}

func (a *API) bulkProxies(w http.ResponseWriter, r *http.Request) {
	result := bulkResult{Errors: []domain.ImportError{}}
	defaultScheme := r.URL.Query().Get("default_scheme")
	if defaultScheme == "" {
		defaultScheme = "http"
	}
	if defaultScheme != "http" && defaultScheme != "socks5" {
		writeError(w, http.StatusBadRequest, "invalid_scheme", "default scheme must be http or socks5")
		return
	}
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "add"
	}
	if mode != "add" && mode != "upsert" {
		writeError(w, http.StatusBadRequest, "invalid_mode", "mode must be add or upsert")
		return
	}
	var addBatch []domain.Proxy
	upsertBatch := map[string]domain.Proxy{}
	var applied int64
	flush := func() error {
		if mode == "add" {
			if len(addBatch) == 0 {
				return nil
			}
			if err := a.store.ImportProxies(r.Context(), addBatch); err != nil {
				return err
			}
			applied += int64(len(addBatch))
			addBatch = nil
			return nil
		}
		if len(upsertBatch) == 0 {
			return nil
		}
		items := make([]domain.Proxy, 0, len(upsertBatch))
		for _, item := range upsertBatch {
			items = append(items, item)
		}
		n, err := a.store.UpsertProxyBatch(r.Context(), items)
		if err != nil {
			return err
		}
		applied += n
		upsertBatch = map[string]domain.Proxy{}
		return nil
	}
	err := bulkLines(r, func(lineNo int, line string) error {
		if strings.TrimSpace(line) == "" {
			return nil
		}
		item, err := domain.ParseProxyLine(line, defaultScheme)
		if err != nil {
			result.Invalid++
			if len(result.Errors) < bulkMaxErrors {
				result.Errors = append(result.Errors, domain.ImportError{Line: lineNo, Message: err.Error()})
			}
			return nil
		}
		if mode == "add" {
			addBatch = append(addBatch, item)
			if len(addBatch) >= bulkBatchSize {
				return flush()
			}
			return nil
		}
		username := ""
		if item.Username != nil {
			username = *item.Username
		}
		key := item.Scheme + "\x00" + item.Host + "\x00" + strconv.Itoa(item.Port) + "\x00" + username
		upsertBatch[key] = item
		if len(upsertBatch) >= bulkBatchSize {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	if err != nil {
		a.bulkFailure(w, applied, result, err)
		return
	}
	result.Applied = int(applied)
	writeJSON(w, http.StatusOK, result)
}

func (a *API) bulkRoblox(w http.ResponseWriter, r *http.Request) {
	result := bulkResult{Errors: []domain.ImportError{}}
	newState := r.URL.Query().Get("state")
	if newState == "" {
		newState = "harvested"
	}
	if newState != "persistent" && newState != "harvested" {
		writeError(w, http.StatusBadRequest, "invalid_state", "state must be persistent or harvested")
		return
	}
	batch := map[string]domain.RobloxAccount{}
	var applied int64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		items := make([]domain.RobloxAccount, 0, len(batch))
		for _, item := range batch {
			items = append(items, item)
		}
		n, err := a.store.UpsertRobloxBatch(r.Context(), items, newState)
		if err != nil {
			return err
		}
		applied += n
		batch = map[string]domain.RobloxAccount{}
		return nil
	}
	err := bulkLines(r, func(lineNo int, line string) error {
		if strings.TrimSpace(line) == "" {
			return nil
		}
		item, err := domain.ParseHarvestLine(line)
		if err != nil {
			result.Invalid++
			if len(result.Errors) < bulkMaxErrors {
				result.Errors = append(result.Errors, domain.ImportError{Line: lineNo, Message: err.Error()})
			}
			return nil
		}
		item.State = newState
		key := strings.ToLower(*item.Username)
		batch[key] = item
		if len(batch) >= bulkBatchSize {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = flush()
	}
	if err != nil {
		a.bulkFailure(w, applied, result, err)
		return
	}
	result.Applied = int(applied)
	writeJSON(w, http.StatusOK, result)
}

func (a *API) bulkFailure(w http.ResponseWriter, applied int64, result bulkResult, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	result.Applied = int(applied)
	writeJSON(w, http.StatusInternalServerError, map[string]any{
		"error": map[string]string{
			"code":    "bulk_failed",
			"message": err.Error(),
		},
		"applied": result.Applied,
		"invalid": result.Invalid,
		"errors":  result.Errors,
	})
}

func bulkLines(r *http.Request, handle func(int, string) error) error {
	reader := bufio.NewReaderSize(r.Body, 64*1024)
	lineNo := 0
	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			lineNo++
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if handleErr := handle(lineNo, line); handleErr != nil {
				return handleErr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

package assets

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ExcludedApp identifies one app excluded from team memory & daily reports.
type ExcludedApp struct {
	Platform string `json:"platform"` // macos | windows | linux
	ID       string `json:"id"`       // bundle ID (macOS) or exe/process name (Windows/Linux)
	Name     string `json:"name"`
}

// MemoryPrefs stores per-user dictation team-sharing toggle and app blacklist.
type MemoryPrefs struct {
	UserID               uuid.UUID     `json:"user_id"`
	ShareDictationToTeam bool          `json:"share_dictation_to_team"`
	ExcludedApps         []ExcludedApp `json:"excluded_apps"`
	UpdatedAt            time.Time     `json:"updated_at"`
}

// UpdateMemoryPrefsInput updates a user's memory privacy preferences.
type UpdateMemoryPrefsInput struct {
	ShareDictationToTeam *bool          `json:"share_dictation_to_team,omitempty"`
	ExcludedApps         *[]ExcludedApp `json:"excluded_apps,omitempty"`
}

// GetMemoryPrefs returns the user's memory privacy preferences (default: sharing on, empty app blacklist).
func (p *Pipeline) GetMemoryPrefs(ctx context.Context, userID uuid.UUID) (*MemoryPrefs, error) {
	prefs := &MemoryPrefs{
		UserID:               userID,
		ShareDictationToTeam: true,
		ExcludedApps:         []ExcludedApp{},
	}
	var appsBytes []byte
	err := p.pool.QueryRow(ctx, `
		SELECT share_dictation_to_team, excluded_apps, updated_at
		FROM user_memory_prefs
		WHERE user_id = $1
	`, userID).Scan(&prefs.ShareDictationToTeam, &appsBytes, &prefs.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return prefs, nil
	}
	if err != nil {
		return nil, err
	}
	if len(appsBytes) > 0 {
		_ = json.Unmarshal(appsBytes, &prefs.ExcludedApps)
	}
	if prefs.ExcludedApps == nil {
		prefs.ExcludedApps = []ExcludedApp{}
	}
	return prefs, nil
}

// UpdateMemoryPrefs upserts a user's privacy preferences.
func (p *Pipeline) UpdateMemoryPrefs(ctx context.Context, userID uuid.UUID, in UpdateMemoryPrefsInput) (*MemoryPrefs, error) {
	cur, err := p.GetMemoryPrefs(ctx, userID)
	if err != nil {
		return nil, err
	}
	share := cur.ShareDictationToTeam
	if in.ShareDictationToTeam != nil {
		share = *in.ShareDictationToTeam
	}
	apps := cur.ExcludedApps
	if in.ExcludedApps != nil {
		apps = sanitizeExcludedApps(*in.ExcludedApps)
	}
	appsBytes, err := json.Marshal(apps)
	if err != nil {
		return nil, err
	}
	var updatedAt time.Time
	err = p.pool.QueryRow(ctx, `
		INSERT INTO user_memory_prefs (user_id, share_dictation_to_team, excluded_apps, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (user_id) DO UPDATE SET
			share_dictation_to_team = EXCLUDED.share_dictation_to_team,
			excluded_apps = EXCLUDED.excluded_apps,
			updated_at = now()
		RETURNING updated_at
	`, userID, share, appsBytes).Scan(&updatedAt)
	if err != nil {
		return nil, err
	}
	return &MemoryPrefs{
		UserID:               userID,
		ShareDictationToTeam: share,
		ExcludedApps:         apps,
		UpdatedAt:            updatedAt,
	}, nil
}

func sanitizeExcludedApps(in []ExcludedApp) []ExcludedApp {
	seen := make(map[string]struct{}, len(in))
	out := make([]ExcludedApp, 0, len(in))
	for _, a := range in {
		plat := strings.ToLower(strings.TrimSpace(a.Platform))
		switch plat {
		case "macos", "windows", "linux":
		default:
			plat = "macos"
		}
		id := strings.TrimSpace(a.ID)
		name := strings.TrimSpace(a.Name)
		if id == "" && name == "" {
			continue
		}
		if id == "" {
			id = name
		}
		if name == "" {
			name = id
		}
		key := plat + "|" + strings.ToLower(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, ExcludedApp{
			Platform: plat,
			ID:       id,
			Name:     name,
		})
	}
	return out
}

// MatchesExcludedApp reports whether appBundle or appName matches any excluded app entry.
func MatchesExcludedApp(excluded []ExcludedApp, appBundle, appName string) bool {
	if len(excluded) == 0 {
		return false
	}
	bundle := strings.ToLower(strings.TrimSpace(appBundle))
	name := strings.ToLower(strings.TrimSpace(appName))
	if bundle == "" && name == "" {
		return false
	}
	for _, e := range excluded {
		eid := strings.ToLower(strings.TrimSpace(e.ID))
		ename := strings.ToLower(strings.TrimSpace(e.Name))
		if bundle != "" && eid != "" && bundle == eid {
			return true
		}
		if name != "" && ((ename != "" && name == ename) || (eid != "" && name == eid)) {
			return true
		}
	}
	return false
}

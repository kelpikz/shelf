package sites

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Changes holds the settings to change. A nil field stays the same; at least
// one must be set, and not both Visibility and Archived. Name cannot be
// empty; an empty Description clears it. The JSON tags are
// used by the CLI API.
type Changes struct {
	Visibility  *Visibility `json:"visibility"`
	Archived    *bool       `json:"archived"`
	Name        *string     `json:"name"`
	Description *string     `json:"description"`
}

const (
	MaxName        = 80  // runes
	MaxDescription = 280 // runes
)

var ErrBadChange = errors.New("bad change")

// Change returns the record produced by this write, even if another request
// changes or deletes the Site before the caller sends its response.
func (s *Sites) Change(ctx context.Context, path string, change Changes) (Site, error) {
	if change.Visibility == nil && change.Archived == nil && change.Name == nil && change.Description == nil {
		return Site{}, fmt.Errorf("%w: nothing to change", ErrBadChange)
	}
	if change.Visibility != nil && change.Archived != nil {
		return Site{}, fmt.Errorf("%w: change visibility or archived, not both", ErrBadChange)
	}
	if change.Visibility != nil {
		switch *change.Visibility {
		case Public, Private, Unlisted:
		default:
			return Site{}, fmt.Errorf("%w: visibility is public, unlisted, or private", ErrBadChange)
		}
	}
	var err error
	if change.Name, err = cleanText(change.Name, "name", MaxName); err != nil {
		return Site{}, err
	}
	if change.Name != nil && *change.Name == "" {
		return Site{}, fmt.Errorf("%w: a Site needs a name", ErrBadChange)
	}
	if change.Description, err = cleanText(change.Description, "description", MaxDescription); err != nil {
		return Site{}, err
	}
	// NULL keeps the old value.
	site, err := scanSite(s.db.QueryRowContext(ctx, `UPDATE sites SET
		 visibility = COALESCE(?, visibility), archived = COALESCE(?, archived),
		 name = COALESCE(?, name), description = COALESCE(?, description)
		 WHERE path = ? RETURNING `+siteColumns,
		change.Visibility, change.Archived, change.Name, change.Description, path))
	if errors.Is(err, sql.ErrNoRows) {
		return Site{}, ErrNotFound
	}
	if err != nil {
		return Site{}, err
	}
	return site, nil
}

// cleanText trims s and checks that it is one line of at most max runes.
func cleanText(s *string, field string, max int) (*string, error) {
	if s == nil {
		return nil, nil
	}
	v := strings.TrimSpace(*s)
	if utf8.RuneCountInString(v) > max || strings.ContainsFunc(v, unicode.IsControl) {
		return nil, fmt.Errorf("%w: the %s has at most %d characters, on one line", ErrBadChange, field, max)
	}
	return &v, nil
}

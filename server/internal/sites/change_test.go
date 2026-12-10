package sites

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestChangeNameAndDescription(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()
	if _, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "notes"})); err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }
	if site, _, _ := s.Get(ctx, "notes"); site.Name != "notes" {
		t.Fatalf("a new Site is named %q, want its path", site.Name)
	}

	got, err := s.Change(ctx, "notes", Changes{Name: str("  My notes "), Description: str("Short notes.")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "My notes" || got.Description != "Short notes." || got.Visibility != Private {
		t.Fatalf("got %+v", got)
	}

	// A nil field stays the same; an empty description clears it.
	got, err = s.Change(ctx, "notes", Changes{Description: str("")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "My notes" || got.Description != "" {
		t.Fatalf("got %+v", got)
	}

	// A re-upload keeps the name.
	if _, err := s.Publish(ctx, "notes", Folder, tarGz(t, entry{name: "index.html", body: "v2"})); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := s.Get(ctx, "notes"); again.Name != "My notes" {
		t.Fatalf("after re-upload: %+v", again)
	}

	for _, bad := range []Changes{
		{},
		{Name: str("")},
		{Name: str("   ")},
		{Name: str(strings.Repeat("a", MaxName+1))},
		{Description: str(strings.Repeat("a", MaxDescription+1))},
		{Description: str("two\nlines")},
	} {
		if _, err := s.Change(ctx, "notes", bad); !errors.Is(err, ErrBadChange) {
			t.Errorf("%+v: got %v, want ErrBadChange", bad, err)
		}
	}
}

func TestChangeReturnsItsOwnWrite(t *testing.T) {
	s, _ := newSites(t)
	ctx := context.Background()
	if _, err := s.Publish(ctx, "draft", Folder, tarGz(t, entry{name: "index.html", body: "draft"})); err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	for _, visibility := range []Visibility{Public, Private} {
		workers.Add(1)
		go func(v Visibility) {
			defer workers.Done()
			for range 30 {
				result, err := s.Change(ctx, "draft", Changes{Visibility: &v})
				if err != nil {
					t.Error(err)
					return
				}
				if result.Visibility != v {
					t.Errorf("wrote %s, got %s", v, result.Visibility)
					return
				}
			}
		}(visibility)
	}
	workers.Wait()
}

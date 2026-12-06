package releases

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/blurt/team-server/internal/storage"
)

// CacheTTL is how long manifests (and their absence) are cached in memory.
const CacheTTL = 60 * time.Second

// ObjectGetter is the part of storage.ObjectStore the reader needs.
type ObjectGetter interface {
	GetObject(ctx context.Context, key string) ([]byte, string, error)
}

// Reader loads manifests from OSS with a short in-memory cache. A missing
// manifest is not an error: Latest and Release return nil.
type Reader struct {
	store  ObjectGetter
	prefix string
	ttl    time.Duration
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
	group singleflight.Group
}

type cacheEntry struct {
	value   any // *Latest or *Release; nil when the object does not exist
	expires time.Time
}

// NewReader returns a Reader for manifests under prefix R.
func NewReader(store ObjectGetter, prefix string) *Reader {
	return &Reader{store: store, prefix: prefix, ttl: CacheTTL, now: time.Now, cache: map[string]cacheEntry{}}
}

// Latest returns the channel's latest.json, or nil when nothing is published.
func (r *Reader) Latest(ctx context.Context, channel string) (*Latest, error) {
	v, err := r.load(ctx, LatestKey(r.prefix, channel), func(data []byte) (any, error) {
		l, err := ParseLatest(data)
		if err != nil {
			return nil, err
		}
		if l.Channel != channel {
			return nil, fmt.Errorf("latest.json for %s says channel %q", channel, l.Channel)
		}
		return l, nil
	})
	if v == nil || err != nil {
		return nil, err
	}
	return v.(*Latest), nil
}

// Release returns one build's release.json, or nil when it does not exist.
func (r *Reader) Release(ctx context.Context, channel, build string) (*Release, error) {
	v, err := r.load(ctx, ReleaseKey(r.prefix, channel, build), func(data []byte) (any, error) {
		rel, err := ParseRelease(data)
		if err != nil {
			return nil, err
		}
		if rel.Channel != channel || rel.Build != build {
			return nil, fmt.Errorf("release.json at %s/%s says %s/%s", channel, build, rel.Channel, rel.Build)
		}
		return rel, nil
	})
	if v == nil || err != nil {
		return nil, err
	}
	return v.(*Release), nil
}

func (r *Reader) load(ctx context.Context, key string, parse func([]byte) (any, error)) (any, error) {
	r.mu.Lock()
	if e, ok := r.cache[key]; ok && r.now().Before(e.expires) {
		r.mu.Unlock()
		return e.value, nil
	}
	r.mu.Unlock()

	v, err, _ := r.group.Do(key, func() (any, error) {
		// The request that started the fetch may be cancelled; the shared fetch must not be.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		var value any
		data, _, err := r.store.GetObject(fctx, key)
		switch {
		case errors.Is(err, storage.ErrObjectNotFound):
			value = nil
		case err != nil:
			return nil, fmt.Errorf("read %s: %w", key, err)
		default:
			value, err = parse(data)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
		}
		r.remember(key, value)
		return value, nil
	})
	return v, err
}

// maxCacheEntries bounds the cache; signed-in users can ask for any build number.
const maxCacheEntries = 512

func (r *Reader) remember(key string, value any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if len(r.cache) >= maxCacheEntries {
		for k, e := range r.cache {
			if !now.Before(e.expires) {
				delete(r.cache, k)
			}
		}
		if len(r.cache) >= maxCacheEntries {
			r.cache = map[string]cacheEntry{}
		}
	}
	r.cache[key] = cacheEntry{value: value, expires: now.Add(r.ttl)}
}

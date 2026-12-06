package releases

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestReaderCachesAndExpires(t *testing.T) {
	store := newMemStore()
	rel := testRelease(ChannelStable, "1.3.0", "202612061200", macArtifact(ArchUniversal, "u.dmg"))
	store.publish(t, ChannelStable, map[string]string{PlatformMacOS: rel.Build}, rel)

	rd := NewReader(store, testPrefix)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	rd.now = func() time.Time { return now }
	ctx := context.Background()
	key := LatestKey(testPrefix, ChannelStable)

	for i := 0; i < 3; i++ {
		l, err := rd.Latest(ctx, ChannelStable)
		if err != nil || l == nil || l.Platforms[PlatformMacOS] != rel.Build {
			t.Fatalf("Latest = %+v, %v", l, err)
		}
	}
	if n := store.getCount(key); n != 1 {
		t.Fatalf("GetObject called %d times within TTL, want 1", n)
	}
	now = now.Add(CacheTTL + time.Second)
	if _, err := rd.Latest(ctx, ChannelStable); err != nil {
		t.Fatal(err)
	}
	if n := store.getCount(key); n != 2 {
		t.Fatalf("GetObject called %d times after TTL, want 2", n)
	}

	got, err := rd.Release(ctx, ChannelStable, rel.Build)
	if err != nil || got == nil || got.Version != "1.3.0" {
		t.Fatalf("Release = %+v, %v", got, err)
	}
}

func TestReaderMissingManifestIsNilAndCached(t *testing.T) {
	store := newMemStore()
	rd := NewReader(store, testPrefix)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		l, err := rd.Latest(ctx, ChannelDev)
		if err != nil || l != nil {
			t.Fatalf("Latest on empty store = %+v, %v; want nil, nil", l, err)
		}
		r, err := rd.Release(ctx, ChannelDev, "202612061200")
		if err != nil || r != nil {
			t.Fatalf("Release on empty store = %+v, %v; want nil, nil", r, err)
		}
	}
	if n := store.getCount(LatestKey(testPrefix, ChannelDev)); n != 1 {
		t.Fatalf("missing latest.json fetched %d times, want 1 (negative cache)", n)
	}
}

func TestReaderErrorsAreNotCached(t *testing.T) {
	store := newMemStore()
	store.fail = errors.New("boom")
	rd := NewReader(store, testPrefix)
	ctx := context.Background()
	if _, err := rd.Latest(ctx, ChannelStable); err == nil {
		t.Fatal("expected error")
	}
	store.fail = nil
	if l, err := rd.Latest(ctx, ChannelStable); err != nil || l != nil {
		t.Fatalf("after recovery: %+v, %v", l, err)
	}
}

func TestReaderRejectsMismatchedManifest(t *testing.T) {
	store := newMemStore()
	rel := testRelease(ChannelDev, "1.3.0", "202612061200", macArtifact(ArchUniversal, "u.dmg"))
	// release.json for dev stored under the stable path
	store.putJSON(t, ReleaseKey(testPrefix, ChannelStable, rel.Build), rel)
	rd := NewReader(store, testPrefix)
	if _, err := rd.Release(context.Background(), ChannelStable, rel.Build); err == nil {
		t.Fatal("expected channel mismatch error")
	}
	store.putJSON(t, LatestKey(testPrefix, ChannelStable), &Latest{Schema: 1, Channel: ChannelDev})
	if _, err := rd.Latest(context.Background(), ChannelStable); err == nil {
		t.Fatal("expected latest.json channel mismatch error")
	}
}

func TestReaderConcurrentMissesShareOneFetch(t *testing.T) {
	store := newMemStore()
	store.publish(t, ChannelStable, map[string]string{})
	store.gate = make(chan struct{})
	rd := NewReader(store, testPrefix)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := rd.Latest(context.Background(), ChannelStable); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond) // let the goroutines pile up on the in-flight fetch
	close(store.gate)
	wg.Wait()
	if n := store.getCount(LatestKey(testPrefix, ChannelStable)); n != 1 {
		t.Fatalf("GetObject called %d times for concurrent misses, want 1", n)
	}
}

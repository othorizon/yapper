// Command releases-publish uploads one desktop build to the team server's OSS
// releases prefix and points latest.json at it (docs/design/updates.md).
//
//	go run ./cmd/releases-publish --channel stable --version 1.3.0 --build 202612061200 --commit <sha> \
//	    [--notes-file notes.txt] [--dry-run] <dir>
//
// Credentials come from RELEASES_OSS_REGION, RELEASES_OSS_ENDPOINT, RELEASES_OSS_BUCKET,
// RELEASES_OSS_ACCESS_KEY_ID, RELEASES_OSS_ACCESS_KEY_SECRET and RELEASES_OSS_PREFIX.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/blurt/team-server/internal/releases"
	"github.com/blurt/team-server/internal/storage"
)

const maxNotesBytes = 64 << 10

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr, newOSSStore))
}

// newOSSStore builds the OSS client from env, or returns nil when no credentials are set.
func newOSSStore(env func(string) string) (objectStore, error) {
	names := []string{"RELEASES_OSS_ENDPOINT", "RELEASES_OSS_BUCKET", "RELEASES_OSS_ACCESS_KEY_ID", "RELEASES_OSS_ACCESS_KEY_SECRET"}
	var missing []string
	for _, n := range names {
		if strings.TrimSpace(env(n)) == "" {
			missing = append(missing, n)
		}
	}
	if len(missing) == len(names) {
		return nil, nil
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	c := storage.NewOSSV4Client(env("RELEASES_OSS_REGION"), env("RELEASES_OSS_ENDPOINT"), env("RELEASES_OSS_BUCKET"),
		env("RELEASES_OSS_ACCESS_KEY_ID"), env("RELEASES_OSS_ACCESS_KEY_SECRET"))
	c.HTTPClient.Timeout = 10 * time.Minute // one part or one small file per request
	return c, nil
}

func run(ctx context.Context, args []string, env func(string) string, stdout, stderr io.Writer,
	newStore func(func(string) string) (objectStore, error)) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "releases-publish: "+format+"\n", a...)
		return 1
	}

	fs := flag.NewFlagSet("releases-publish", flag.ContinueOnError)
	fs.SetOutput(stderr)
	channel := fs.String("channel", "", "stable or dev")
	version := fs.String("version", "", "marketing version, e.g. 1.3.0")
	build := fs.String("build", "", "12-digit UTC build stamp YYYYMMDDHHMM, shared by every platform in the run")
	commit := fs.String("commit", "", "source commit")
	notesFile := fs.String("notes-file", "", "plain-text release notes")
	dryRun := fs.Bool("dry-run", false, "print release.json and latest.json, upload nothing")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: releases-publish --channel stable|dev --version X.Y.Z --build YYYYMMDDHHMM --commit SHA [--notes-file F] [--dry-run] DIR")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	dir := fs.Arg(0)

	switch {
	case !releases.ValidChannel(*channel):
		return fail("--channel must be stable or dev, got %q", *channel)
	case !releases.ValidBuild(*build):
		return fail("--build must be 12 digits (YYYYMMDDHHMM), got %q", *build)
	case strings.TrimSpace(*version) == "":
		return fail("--version is required")
	case strings.TrimSpace(*commit) == "":
		return fail("--commit is required")
	}

	var notes string
	if *notesFile != "" {
		b, err := os.ReadFile(*notesFile)
		if err != nil {
			return fail("read notes: %v", err)
		}
		if len(b) > maxNotesBytes {
			return fail("notes file is larger than %d bytes", maxNotesBytes)
		}
		notes = strings.TrimSpace(string(b))
	}

	prefix := strings.Trim(strings.TrimSpace(env("RELEASES_OSS_PREFIX")), "/")
	store, err := newStore(env)
	if err != nil {
		return fail("OSS credentials: %v", err)
	}
	if !*dryRun {
		if store == nil {
			return fail("set RELEASES_OSS_ENDPOINT, RELEASES_OSS_BUCKET, RELEASES_OSS_ACCESS_KEY_ID and RELEASES_OSS_ACCESS_KEY_SECRET")
		}
		if prefix == "" {
			return fail("set RELEASES_OSS_PREFIX to the server's releases prefix (OSS_RELEASES_PREFIX, e.g. prod/releases)")
		}
	} else if prefix == "" {
		prefix = "<RELEASES_OSS_PREFIX>"
	}

	files, err := scanDir(dir, func(name string) {
		fmt.Fprintf(stderr, "skipping %s\n", name)
	})
	if err != nil {
		return fail("%v", err)
	}
	rel := &releases.Release{
		Schema:      releases.SchemaVersion,
		Channel:     *channel,
		Version:     strings.TrimSpace(*version),
		Build:       *build,
		Commit:      strings.TrimSpace(*commit),
		PublishedAt: time.Now().UTC().Truncate(time.Second),
		Notes:       notes,
	}
	for _, f := range files {
		rel.Artifacts = append(rel.Artifacts, f.Artifact)
	}

	p := newPublisher(store, prefix, stdout, stderr)
	if err := p.run(ctx, rel, files, *dryRun); err != nil {
		if errors.Is(err, context.Canceled) {
			return fail("interrupted")
		}
		return fail("%v", err)
	}
	return 0
}

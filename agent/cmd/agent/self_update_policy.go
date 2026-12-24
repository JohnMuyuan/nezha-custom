package main

import (
	"github.com/blang/semver"
	"github.com/nezhahq/go-github-selfupdate/selfupdate"
	"strings"
	"sync/atomic"
)

var updateInProgress atomic.Bool

type releaseUpdater interface {
	DetectLatest(string) (*selfupdate.Release, bool, error)
	UpdateTo(*selfupdate.Release, string) error
}

// Detect and install the same release. UpdateSelf checks equality only, so a
// lagging mirror could otherwise downgrade even a scheduled update.
func installNewerRelease(updater releaseUpdater, repo, path string, current semver.Version) (*selfupdate.Release, error) {
	release, found, err := updater.DetectLatest(repo)
	if err != nil || !found || release == nil || !release.Version.GT(current) {
		return nil, err
	}
	if err := updater.UpdateTo(release, path); err != nil {
		return nil, err
	}
	return release, nil
}

// selfUpdateSourceMatchesBuild reports whether the configured release feed
// carries this build. A custom build without its own injected repository would
// otherwise be replaced by a stock upstream agent, losing relay and failover.
func selfUpdateSourceMatchesBuild(version, customRepo string) bool {
	return !strings.Contains(version, "-custom.") || strings.TrimSpace(customRepo) != ""
}

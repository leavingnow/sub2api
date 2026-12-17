//go:build unit

package service

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type updateServiceCacheStub struct {
	data string
}

func (s *updateServiceCacheStub) GetUpdateInfo(context.Context) (string, error) {
	if s.data == "" {
		return "", errors.New("cache miss")
	}
	return s.data, nil
}

func (s *updateServiceCacheStub) SetUpdateInfo(_ context.Context, data string, _ time.Duration) error {
	s.data = data
	return nil
}

type updateServiceGitHubClientStub struct {
	release        *GitHubRelease
	recentReleases []*GitHubRelease
	recentErr      error
	latestRepo     string
	recentRepo     string
	downloadURL    string
	downloadErr    error
}

func (s *updateServiceGitHubClientStub) FetchLatestRelease(_ context.Context, repo string) (*GitHubRelease, error) {
	s.latestRepo = repo
	return s.release, nil
}

func (s *updateServiceGitHubClientStub) FetchRecentReleases(_ context.Context, repo string, _ int) ([]*GitHubRelease, error) {
	s.recentRepo = repo
	return s.recentReleases, s.recentErr
}

func (s *updateServiceGitHubClientStub) DownloadFile(_ context.Context, url, _ string, _ int64) error {
	if s.downloadErr == nil {
		panic("unexpected download")
	}
	s.downloadURL = url
	return s.downloadErr
}

func (s *updateServiceGitHubClientStub) FetchChecksumFile(context.Context, string) ([]byte, error) {
	panic("FetchChecksumFile should not be called when no update is available")
}

func TestUpdateServiceRecognizesFourComponentVersion(t *testing.T) {
	client := &updateServiceGitHubClientStub{release: &GitHubRelease{TagName: "v0.2.24.5"}}
	svc := NewUpdateService(&updateServiceCacheStub{}, client, "0.2.24", "release")
	info, err := svc.CheckUpdate(context.Background(), true)
	require.NoError(t, err)
	require.Equal(t, "0.2.24.5", info.LatestVersion)
	require.True(t, info.HasUpdate)
	require.Positive(t, compareVersions("0.2.24.10", "0.2.24.5"))
	require.Negative(t, compareVersions("0.2.24.5", "0.2.25"))
}

func TestUpdateServiceUsesPersonalReleaseRepository(t *testing.T) {
	ctx := context.Background()
	archiveName := "sub2api_0.2.24_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	channelURL := "https://github.com/leavingnow/sub2api/releases/download/v0.2.24/"
	officialURL := "https://github.com/Wei-Shaw/sub2api/releases/download/v0.2.24/"
	stopDownload := errors.New("stop test before replacing the executable")
	client := &updateServiceGitHubClientStub{
		release: &GitHubRelease{
			TagName: "v0.2.24",
			Assets: []GitHubAsset{
				{Name: archiveName, BrowserDownloadURL: channelURL + archiveName},
				{Name: "checksums.txt", BrowserDownloadURL: channelURL + "checksums.txt"},
			},
		},
		downloadErr: stopDownload,
	}
	svc := NewUpdateService(&updateServiceCacheStub{}, client, "0.2.23", "release")

	info, err := svc.CheckUpdate(ctx, true)
	require.NoError(t, err)
	require.True(t, info.HasUpdate)
	require.Equal(t, "0.2.24", info.LatestVersion)
	require.Equal(t, "leavingnow/sub2api", client.latestRepo)
	_, err = svc.ListRollbackVersions(ctx)
	require.NoError(t, err)
	require.Equal(t, "leavingnow/sub2api", client.recentRepo)

	require.ErrorIs(t, svc.PerformUpdate(ctx), stopDownload)
	require.Equal(t, channelURL+archiveName, client.downloadURL)

	client.downloadURL = ""
	client.release.Assets[1].BrowserDownloadURL = officialURL + "checksums.txt"
	require.ErrorContains(t, svc.PerformUpdate(ctx), "invalid checksum URL")
	require.Empty(t, client.downloadURL)
	client.release.Assets[0].BrowserDownloadURL = officialURL + archiveName
	require.ErrorContains(t, svc.PerformUpdate(ctx), "invalid download URL")
	require.Empty(t, client.downloadURL)
}

func TestUpdateServiceReportsPersonalReleaseAtCurrentVersion(t *testing.T) {
	const releaseURL = "https://github.com/leavingnow/sub2api/releases/tag/v0.2.30"
	client := &updateServiceGitHubClientStub{
		release: &GitHubRelease{
			TagName: "v0.2.30",
			Name:    "Sub2API 0.2.30 个人修复版",
			HTMLURL: releaseURL,
		},
	}
	svc := NewUpdateService(&updateServiceCacheStub{}, client, "0.2.30", "release")

	info, err := svc.CheckUpdate(context.Background(), true)
	require.NoError(t, err)
	require.Equal(t, "leavingnow/sub2api", client.latestRepo)
	require.Equal(t, "0.2.30", info.CurrentVersion)
	require.Equal(t, "0.2.30", info.LatestVersion)
	require.False(t, info.HasUpdate)
	require.NotNil(t, info.ReleaseInfo)
	require.Equal(t, releaseURL, info.ReleaseInfo.HTMLURL)

	cached, err := svc.CheckUpdate(context.Background(), false)
	require.NoError(t, err)
	require.True(t, cached.Cached)
	require.NotNil(t, cached.ReleaseInfo)
	require.Equal(t, releaseURL, cached.ReleaseInfo.HTMLURL)
}

func TestUpdateServicePerformUpdateNoUpdateReturnsSentinel(t *testing.T) {
	svc := NewUpdateService(
		&updateServiceCacheStub{},
		&updateServiceGitHubClientStub{
			release: &GitHubRelease{
				TagName: "v0.1.132",
				Name:    "v0.1.132",
			},
		},
		"0.1.132",
		"release",
	)

	err := svc.PerformUpdate(context.Background())

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrNoUpdateAvailable))
	require.ErrorIs(t, err, ErrNoUpdateAvailable)
}

func newRollbackTestService(current string, releases []*GitHubRelease) *UpdateService {
	return NewUpdateService(
		&updateServiceCacheStub{},
		&updateServiceGitHubClientStub{recentReleases: releases},
		current,
		"release",
	)
}

func TestUpdateServiceListRollbackVersionsFiltersAndCaps(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.148", PublishedAt: "2026-07-09T00:00:00Z"},                       // newer than current: excluded
		{TagName: "v0.1.147", PublishedAt: "2026-07-08T00:00:00Z"},                       // current: excluded
		{TagName: "v0.1.146-rc1", PublishedAt: "2026-07-07T12:00:00Z", Prerelease: true}, // prerelease: excluded
		{TagName: "v0.1.146", PublishedAt: "2026-07-07T00:00:00Z"},
		{TagName: "v0.1.145", PublishedAt: "2026-07-06T00:00:00Z", Draft: true}, // draft: excluded
		{TagName: "v0.1.144", PublishedAt: "2026-07-05T00:00:00Z"},
		{TagName: "v0.1.144", PublishedAt: "2026-07-05T00:00:00Z"}, // duplicate: excluded
		{TagName: "v0.1.143", PublishedAt: "2026-07-04T00:00:00Z"},
		{TagName: "v0.1.142", PublishedAt: "2026-07-03T00:00:00Z"}, // beyond cap of 3: excluded
	}
	svc := newRollbackTestService("0.1.147", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Len(t, versions, 3)
	require.Equal(t, "0.1.146", versions[0].Version)
	require.Equal(t, "0.1.144", versions[1].Version)
	require.Equal(t, "0.1.143", versions[2].Version)
}

func TestUpdateServiceListRollbackVersionsSortsUnorderedInput(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.144"},
		{TagName: "v0.1.146"},
		{TagName: "v0.1.145"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Len(t, versions, 3)
	require.Equal(t, "0.1.146", versions[0].Version)
	require.Equal(t, "0.1.145", versions[1].Version)
	require.Equal(t, "0.1.144", versions[2].Version)
}

func TestUpdateServiceListRollbackVersionsEmptyWhenNoneOlder(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.147"},
		{TagName: "v0.1.148"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Empty(t, versions)
}

func TestUpdateServiceListRollbackVersionsPropagatesFetchError(t *testing.T) {
	svc := NewUpdateService(
		&updateServiceCacheStub{},
		&updateServiceGitHubClientStub{recentErr: errors.New("github unavailable")},
		"0.1.147",
		"release",
	)

	_, err := svc.ListRollbackVersions(context.Background())

	require.Error(t, err)
	require.Contains(t, err.Error(), "github unavailable")
}

func TestUpdateServiceRollbackToVersionRejectsDisallowedTargets(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.1.148"},
		{TagName: "v0.1.147"},
		{TagName: "v0.1.146"},
		{TagName: "v0.1.145"},
		{TagName: "v0.1.144"},
		{TagName: "v0.1.143"},
		{TagName: "v0.1.142"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	for _, target := range []string{
		"",         // empty
		"0.1.147",  // current version
		"v0.1.147", // current version with prefix
		"0.1.148",  // newer than current
		"0.1.142",  // older than the 3 most recent
		"9.9.9",    // nonexistent
	} {
		err := svc.RollbackToVersion(context.Background(), target)
		require.ErrorIs(t, err, ErrRollbackVersionNotAllowed, "target %q should be rejected", target)
	}
}

func TestUpdateServiceRollbackToVersionAcceptsVPrefix(t *testing.T) {
	// No platform asset in the release: the target passes the allowlist check
	// and fails later at asset lookup, proving the version itself was accepted.
	releases := []*GitHubRelease{
		{TagName: "v0.1.147"},
		{TagName: "v0.1.146"},
	}
	svc := newRollbackTestService("0.1.147", releases)

	err := svc.RollbackToVersion(context.Background(), "v0.1.146")

	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRollbackVersionNotAllowed)
	require.Contains(t, err.Error(), "no compatible release found")
}

package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetLatestTagFromRegistrySkipsUnparseableTags(t *testing.T) {
	// semver/v3 is stricter than the v1 this lookup migrated from, so a
	// registry tag list can contain forms NewVersion rejects (4-segment,
	// non-semver). Those tags must be skipped without failing the whole
	// lookup; the remaining valid tags still determine the latest release.
	tags := []string{
		"1.2.3.4",
		"not-a-semver-tag",
		"1.10.0",
		"1.9.2",
	}

	latest, err := getLatestTagFromRegistry(
		"registry.somebigbank.com/some/image",
		func(_ string) ([]string, error) { return tags, nil },
		func(_ string) bool { return true },
	)
	require.NoError(t, err)
	require.Equal(t, "1.10.0", latest)
}

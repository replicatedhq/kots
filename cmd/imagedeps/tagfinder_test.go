package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetLatestTagFromRegistryFailsLoudlyOnUnparseableTag(t *testing.T) {
	// semver v1.5.0 and v3.5.0 parse identically (verified by probe), so the
	// v1→v3 module migration must not change this lookup's behavior: a
	// matched tag that NewVersion rejects is an input error that must fail
	// loudly, naming the tag. Skipping it could silently pin an older
	// release when the unparseable tag is the newest.
	tags := []string{
		"1.2.3.4",
		"1.10.0",
	}

	_, err := getLatestTagFromRegistry(
		"registry.somebigbank.com/some/image",
		func(_ string) ([]string, error) { return tags, nil },
		func(_ string) bool { return true },
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "parse semver")
	require.Contains(t, err.Error(), "1.2.3.4")
}

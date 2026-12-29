package main

import (
	"os"
	"path"
	"testing"
	"time"

	"github.com/google/go-github/v94/github"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
)

var (
	minioTags = []string{
		"RELEASE.2023-12-20T01-00-02Z",
		"RELEASE.2023-11-01T18-37-24Z",
		"RELEASE.2023-10-31T18-37-23Z",
		"RELEASE.2023-10-30T18-37-22Z",
	}

	rqliteTags = []string{
		"7.21.4-r1",
		"7.21.4-r0",
		"7.21.4",
		"7.20.3",
		"7.19.2",
		"6.18.1",
	}

	dexTags = []string{
		"2.37.0-r0",
		"2.37.0",
		"2.36.0",
		"2.35.0",
		"2.34.0",
	}

	schemaheroTags = []string{
		"0.13.2",
		"0.13.1",
		"0.12.7",
		"0.12.2",
	}

	lvpTags = []string{
		"0.3.3",
		"0.3.2",
		"0.3.1",
	}
)

func makeReleases(tags []string) []*github.RepositoryRelease {
	var releases []*github.RepositoryRelease
	tm := time.Now()
	for _, t := range tags {
		r := github.RepositoryRelease{
			TagName:     t,
			PublishedAt: &github.Timestamp{Time: tm},
		}
		releases = append(releases, &r)
		tm = tm.Add(time.Second * -1)
	}
	return releases
}

func TestFunctional(t *testing.T) {
	tt := []struct {
		name        string
		fn          tagFinderFn
		replacers   []*replacer
		expectError bool
	}{
		{
			name: "minio",
			fn: getTagFinder(
				withRepoGetTags(
					func(_ string) ([]string, error) {
						return minioTags, nil
					},
				),
			),
		},
		{
			name: "schemahero",
			fn: getTagFinder(
				withRepoGetTags(
					func(_ string) ([]string, error) {
						return schemaheroTags, nil
					},
				),
			),
			replacers: []*replacer{
				getMakefileReplacer("test.mk"),
				getDockerfileReplacer("test.Dockerfile"),
			},
		},
		{
			name: "rqlite",
			fn: getTagFinder(
				withRepoGetTags(
					func(_ string) ([]string, error) {
						return rqliteTags, nil
					},
				),
			),
		},
		{
			name: "dex",
			fn: getTagFinder(
				withRepoGetTags(
					func(_ string) ([]string, error) {
						return dexTags, nil
					},
				),
			),
		},
		{
			name: "lvp",
			fn: getTagFinder(
				withRepoGetTags(
					func(_ string) ([]string, error) {
						return lvpTags, nil
					},
				),
			),
		},
	}

	for _, tc := range tt {
		t.Run(tc.name, func(t *testing.T) {
			rootDir := path.Join("testdata", tc.name)

			expectedConstants, err := os.ReadFile(path.Join(rootDir, "constants.go"))
			require.Nil(t, err)

			expectedEnvs, err := os.ReadFile(path.Join(rootDir, ".image.env"))
			require.Nil(t, err)

			tempDir := t.TempDir()
			constantFile := path.Join(tempDir, "constants.go")
			envFile := path.Join(tempDir, ".image.env")
			inputSpec := path.Join(rootDir, "input-spec")

			// since replacers will update the actual files, not create new ones, copy the files over to the tmp directory
			// and compare the results with the expected files
			if len(tc.replacers) > 0 {
				inputDir := path.Join(rootDir, "replacers", "input")
				outputDir := path.Join(tempDir, "replacers", "actual")

				err := copyDirFiles(inputDir, outputDir)
				require.Nil(t, err)

				// update replacers paths to point to the tmp dir
				for _, r := range tc.replacers {
					r.path = path.Join(outputDir, r.path)
				}
			}

			ctx := generationContext{
				inputFilename:          inputSpec,
				outputConstantFilename: constantFile,
				outputEnvFilename:      envFile,
				replacers:              tc.replacers,
				tagFinderFn:            tc.fn,
			}

			err = generateTaggedImageFiles(ctx)
			if tc.expectError {
				require.NotNil(t, err)
				return
			}

			require.Nil(t, err)

			actualConstants, err := os.ReadFile(constantFile)
			require.Nil(t, err)

			actualEnv, err := os.ReadFile(envFile)
			require.Nil(t, err)

			require.Equal(t, string(expectedConstants), string(actualConstants))
			require.Equal(t, string(expectedEnvs), string(actualEnv))

			if len(tc.replacers) > 0 {
				expectedDir := path.Join(rootDir, "replacers", "expected")
				actualDir := path.Join(tempDir, "replacers", "actual")

				files, err := os.ReadDir(expectedDir)
				require.Nil(t, err)

				for _, f := range files {
					expectedContent, err := os.ReadFile(path.Join(expectedDir, f.Name()))
					require.Nil(t, err)

					actualContent, err := os.ReadFile(path.Join(actualDir, f.Name()))
					require.Nil(t, err)

					require.Equal(t, string(expectedContent), string(actualContent))
				}
			}
		})
	}
}

func TestGithubClientOptions(t *testing.T) {
	original, had := os.LookupEnv(githubAuthTokenEnvironmentVarName)
	t.Cleanup(func() {
		if had {
			os.Setenv(githubAuthTokenEnvironmentVarName, original)
		} else {
			os.Unsetenv(githubAuthTokenEnvironmentVarName)
		}
	})

	// No token configured: anonymous client.
	os.Unsetenv(githubAuthTokenEnvironmentVarName)
	require.Empty(t, githubClientOptions())
	_, err := github.NewClient(githubClientOptions()...)
	require.NoError(t, err)

	// Exported-but-empty token (CI with an unset secret): go-github's
	// WithAuthToken rejects an empty token at client construction, so the
	// options must stay empty and requests anonymous, as the pre-v94
	// oauth2 transport behaved for an empty access token.
	os.Setenv(githubAuthTokenEnvironmentVarName, "")
	require.Empty(t, githubClientOptions(), "an empty GITHUB_AUTH_TOKEN must not produce an auth option")
	_, err = github.NewClient(githubClientOptions()...)
	require.NoError(t, err, "client construction must stay anonymous for an empty token")

	// Real token: authenticated client.
	os.Setenv(githubAuthTokenEnvironmentVarName, "ghp_test_token")
	require.Len(t, githubClientOptions(), 1)
	_, err = github.NewClient(githubClientOptions()...)
	require.NoError(t, err)
}

func copyDirFiles(inputDir string, outputDir string) error {
	files, err := os.ReadDir(inputDir)
	if err != nil {
		return errors.Wrapf(err, "failed to read input dir %s", inputDir)
	}

	err = os.MkdirAll(outputDir, 0755)
	if err != nil {
		return errors.Wrapf(err, "failed to create output dir %s", outputDir)
	}

	for _, f := range files {
		content, err := os.ReadFile(path.Join(inputDir, f.Name()))
		if err != nil {
			return errors.Wrapf(err, "failed to read file %s", path.Join(inputDir, f.Name()))
		}

		err = os.WriteFile(path.Join(outputDir, f.Name()), []byte(content), 0644)
		if err != nil {
			return errors.Wrapf(err, "failed to write to file %s", path.Join(outputDir, f.Name()))
		}
	}

	return nil
}

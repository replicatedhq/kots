// Based on replicatedhq/embedded-cluster .github/actions/previous-release.
const { appendFileSync } = require('node:fs');

// Release tags are vMAJOR.MINOR.PATCH. Tags with a suffix, such as nightly
// builds, do not match.
const SEMVER = /^v(\d+)\.(\d+)\.(\d+)$/;

function parse(tag) {
  const match = SEMVER.exec(tag);
  return match ? match.slice(1).map(Number) : null;
}

function compare(a, b) {
  for (let i = 0; i < 3; i++) {
    if (a[i] !== b[i]) return a[i] - b[i];
  }
  return 0;
}

async function main() {
  const current = process.env.INPUT_VERSION;
  const token = process.env.INPUT_TOKEN;
  const repository = process.env.GITHUB_REPOSITORY;
  if (!current || !token || !repository || !process.env.GITHUB_OUTPUT) {
    throw new Error('version, token, GITHUB_REPOSITORY, and GITHUB_OUTPUT are required');
  }
  const currentVersion = parse(current);
  if (!currentVersion) {
    throw new Error(`Current version is not vMAJOR.MINOR.PATCH: ${current}`);
  }

  // Take the highest release below the current version, not the newest one,
  // so re-runs and backports get the right base. Ignore the prerelease flag:
  // goreleaser creates every release as a prerelease and it is promoted later.
  // Skip drafts: they can point at tags that do not exist.
  let best = null;
  const apiUrl = process.env.GITHUB_API_URL || 'https://api.github.com';
  for (let page = 1; ; page++) {
    const response = await fetch(`${apiUrl}/repos/${repository}/releases?per_page=100&page=${page}`, {
      headers: {
        Authorization: `Bearer ${token}`,
        Accept: 'application/vnd.github+json',
        'X-GitHub-Api-Version': '2022-11-28',
      },
    });
    if (!response.ok) {
      throw new Error(`Failed to read GitHub releases: HTTP ${response.status}`);
    }

    const releases = await response.json();
    for (const release of releases) {
      if (release.draft) continue;
      const version = parse(release.tag_name);
      if (!version || compare(version, currentVersion) >= 0) continue;
      if (!best || compare(version, best.version) > 0) {
        best = { tag: release.tag_name, version };
      }
    }
    if (releases.length < 100) break;
  }

  if (!best) {
    throw new Error('No previous GitHub release found');
  }
  console.log(`Release notes base: ${best.tag}`);
  appendFileSync(process.env.GITHUB_OUTPUT, `base-version=${best.tag}\n`);
}

main().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});

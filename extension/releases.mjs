const REPOSITORY = "ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID";
const LATEST_URL = `https://api.github.com/repos/${REPOSITORY}/releases/latest`;
const RELEASE_URL = `https://github.com/${REPOSITORY}/releases/tag/`;
const STABLE_VERSION = /^(v?)((?:0|[1-9]\d{0,8})(?:\.(?:0|[1-9]\d{0,8})){2})$/;

function stableVersion(tag) {
  const match = typeof tag === "string" && STABLE_VERSION.exec(tag);
  return match && match[0] === tag ? match : null;
}

export async function checkLatestRelease(currentVersion, request = fetch) {
  const current = stableVersion(currentVersion);
  if (!current || current[1]) throw new Error("Invalid extension version");
  const response = await request(LATEST_URL, {
    headers: { Accept: "application/vnd.github+json" },
    credentials: "omit",
    redirect: "error",
    referrerPolicy: "no-referrer",
    cache: "no-store",
    signal: AbortSignal.timeout(5000),
  });
  if (response.status === 404) return { state: "no-release" };
  if (response.status !== 200) throw new Error("GitHub release lookup failed");

  const release = await response.json();
  const latest = stableVersion(release?.tag_name);
  if (!latest || (release.draft ?? false) !== false || (release.prerelease ?? false) !== false) throw new Error("Invalid GitHub release");
  const installed = current[2].split(".");
  const available = latest[2].split(".");
  for (let i = 0; i < installed.length; i++) {
    const difference = Number(available[i]) - Number(installed[i]);
    if (difference > 0) return { state: "newer", version: latest[2], url: RELEASE_URL + latest[0] };
    if (difference < 0) break;
  }
  return { state: "current" };
}

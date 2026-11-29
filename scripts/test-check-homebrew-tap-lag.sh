#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
check_script="${script_dir}/check-homebrew-tap-lag.sh"

if [ ! -f "$check_script" ]; then
  printf 'FAIL: missing required file: %s\n' "$check_script" >&2
  exit 1
fi

for tool in jq date sed; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'FAIL: required tool not found on PATH: %s\n' "$tool" >&2
    exit 1
  fi
done

tmp_root="$(mktemp -d)"
trap 'rm -rf "$tmp_root"' EXIT

stub_bin="${tmp_root}/stub-bin"
mkdir -p "$stub_bin"

cat > "${stub_bin}/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 4 ] || [ "$1" != "-fsSL" ] || [ "$2" != "-H" ]; then
  printf 'STUB_CURL_ERROR: unexpected curl invocation:' >&2
  printf ' %q' "$@" >&2
  printf '\n' >&2
  exit 99
fi

header="$3"
url="$4"

case "${header}|${url}" in
  "Accept: application/vnd.github+json|https://api.github.com/repos/peasant-labs/peasant/releases/latest")
    if [ "${STUB_RELEASE_FAIL:-0}" = "1" ]; then
      printf 'curl: (22) The requested URL returned error: 500\n' >&2
      exit 22
    fi
    cat "${STUB_RELEASE_FILE}"
    ;;
  "Accept: application/vnd.github.raw|https://api.github.com/repos/peasant-labs/homebrew-tap/contents/Casks/peasant.rb")
    if [ "${STUB_CASK_FAIL:-0}" = "1" ]; then
      printf 'curl: (22) The requested URL returned error: 404\n' >&2
      exit 22
    fi
    cat "${STUB_CASK_FILE}"
    ;;
  *)
    printf 'STUB_CURL_ERROR: unexpected header/url: %s | %s\n' "$header" "$url" >&2
    exit 99
    ;;
esac
EOF
chmod +x "${stub_bin}/curl"

write_release_json() {
  local out_file="$1"
  local tag="$2"
  local published_at="$3"
  jq -n \
    --arg tag "$tag" \
    --arg published_at "$published_at" \
    '{tag_name: $tag, published_at: $published_at, draft: false, prerelease: false}' > "$out_file"
}

assert_contains() {
  local haystack_file="$1"
  local needle="$2"
  local label="$3"
  if ! grep -Fq -- "$needle" "$haystack_file"; then
    printf 'FAIL [%s]: expected %s to contain: %s\n' "$label" "$haystack_file" "$needle" >&2
    cat "$haystack_file" >&2
    exit 1
  fi
}

assert_line_count() {
  local file="$1"
  local expected="$2"
  local label="$3"
  local actual
  actual="$(wc -l < "$file" | tr -d '[:space:]')"
  if [ "$actual" -ne "$expected" ]; then
    printf 'FAIL [%s]: expected %d line(s) in %s, got %d\n' "$label" "$expected" "$file" "$actual" >&2
    cat "$file" >&2
    exit 1
  fi
}

run_case() {
  local name="$1"
  local expected_rc="$2"
  local now="$3"
  local case_dir="${tmp_root}/${name}"
  mkdir -p "$case_dir"

  local stdout_file="${case_dir}/stdout"
  local stderr_file="${case_dir}/stderr"
  local summary_file="${case_dir}/summary.md"
  : > "$summary_file"

  local rc=0
  PATH="${stub_bin}:${PATH}" \
  GRACE_MINUTES="60" \
  NOW="$now" \
  GITHUB_STEP_SUMMARY="$summary_file" \
    bash "$check_script" >"$stdout_file" 2>"$stderr_file" || rc=$?

  if [ "$rc" -ne "$expected_rc" ]; then
    printf 'FAIL [%s]: expected exit %d, got %d\n' "$name" "$expected_rc" "$rc" >&2
    printf '--- stdout ---\n' >&2
    cat "$stdout_file" >&2
    printf '--- stderr ---\n' >&2
    cat "$stderr_file" >&2
    exit 1
  fi
}

published_at="2023-11-14T22:13:20Z" # epoch 1700000000
now_within_grace="1700001800"       # +30 minutes
now_lagging="1700007200"            # +120 minutes

# 1. current (exit 0)
case_dir="${tmp_root}/current"
mkdir -p "$case_dir"
export STUB_RELEASE_FAIL=0 STUB_CASK_FAIL=0
export STUB_RELEASE_FILE="${case_dir}/release.json"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_release_json "$STUB_RELEASE_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.2"\nend\n' > "$STUB_CASK_FILE"
run_case "current" 0 "$now_lagging"
assert_contains "${case_dir}/stdout" "outcome=current source=0.18.2 tap=0.18.2" "current"
assert_line_count "${case_dir}/summary.md" 1 "current"
assert_contains "${case_dir}/summary.md" "current" "current"

# 2. within-grace (exit 0)
case_dir="${tmp_root}/within_grace"
mkdir -p "$case_dir"
export STUB_RELEASE_FILE="${case_dir}/release.json"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_release_json "$STUB_RELEASE_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "within_grace" 0 "$now_within_grace"
assert_contains "${case_dir}/stdout" "outcome=within-grace source=0.18.2 tap=0.18.1" "within_grace"
assert_line_count "${case_dir}/summary.md" 1 "within_grace"
assert_contains "${case_dir}/summary.md" "within-grace" "within_grace"

# 3. lagging (exit 1, ::error:: with versions, release time, lag, fix)
case_dir="${tmp_root}/lagging"
mkdir -p "$case_dir"
export STUB_RELEASE_FILE="${case_dir}/release.json"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_release_json "$STUB_RELEASE_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "lagging" 1 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::" "lagging"
assert_contains "${case_dir}/stdout" "tap=0.18.1" "lagging"
assert_contains "${case_dir}/stdout" "latest=v0.18.2" "lagging"
assert_contains "${case_dir}/stdout" "published_at=2023-11-14T22:13:20Z" "lagging"
assert_contains "${case_dir}/stdout" "lag=120m" "lagging"
assert_contains "${case_dir}/stdout" "publish-cask" "lagging"
assert_line_count "${case_dir}/summary.md" 1 "lagging"
assert_contains "${case_dir}/summary.md" "lagging" "lagging"

# 4. malformed tap version (exit 2)
case_dir="${tmp_root}/malformed_tap"
mkdir -p "$case_dir"
export STUB_RELEASE_FILE="${case_dir}/release.json"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_release_json "$STUB_RELEASE_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.2-rc.1"\nend\n' > "$STUB_CASK_FILE"
run_case "malformed_tap" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::malformed or non-final semver version" "malformed_tap"

# 5. missing tap version line (exit 2)
case_dir="${tmp_root}/missing_tap_version"
mkdir -p "$case_dir"
export STUB_RELEASE_FILE="${case_dir}/release.json"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_release_json "$STUB_RELEASE_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  name "Peasant"\nend\n' > "$STUB_CASK_FILE"
run_case "missing_tap_version" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::expected exactly 1 version line" "missing_tap_version"

# 6. malformed source version (exit 2)
case_dir="${tmp_root}/malformed_source"
mkdir -p "$case_dir"
export STUB_RELEASE_FILE="${case_dir}/release.json"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_release_json "$STUB_RELEASE_FILE" "v0.18.2-alpha.1" "$published_at"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "malformed_source" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::malformed or non-final release tag" "malformed_source"

# 7. fetch failure on releases/latest (exit 2)
case_dir="${tmp_root}/fetch_fail_release"
mkdir -p "$case_dir"
export STUB_RELEASE_FAIL=1 STUB_CASK_FAIL=0
run_case "fetch_fail_release" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::failed to fetch latest release" "fetch_fail_release"

# 8. fetch failure on Casks/peasant.rb (exit 2)
case_dir="${tmp_root}/fetch_fail_cask"
mkdir -p "$case_dir"
export STUB_RELEASE_FAIL=0 STUB_CASK_FAIL=1
export STUB_RELEASE_FILE="${case_dir}/release.json"
write_release_json "$STUB_RELEASE_FILE" "v0.18.2" "$published_at"
run_case "fetch_fail_cask" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::failed to fetch Casks/peasant.rb" "fetch_fail_cask"

printf 'PASS: all check-homebrew-tap-lag.sh tests passed\n'

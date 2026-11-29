#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
check_script="${script_dir}/check-homebrew-tap-lag.sh"

if [ ! -f "$check_script" ]; then
  printf 'FAIL: missing required file: %s\n' "$check_script" >&2
  exit 1
fi

for tool in perl date sed; do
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

if [ "$#" -eq 6 ] \
  && [ "$1" = "-fsS" ] \
  && [ "$2" = "-o" ] \
  && [ "$3" = "/dev/null" ] \
  && [ "$4" = "-w" ] \
  && [ "$5" = "%{redirect_url}" ] \
  && [ "$6" = "https://github.com/peasant-labs/peasant/releases/latest" ]; then
  if [ "${STUB_REDIRECT_FAIL:-0}" = "1" ]; then
    printf 'curl: (22) The requested URL returned error: 500\n' >&2
    exit 22
  fi
  printf '%s' "${STUB_REDIRECT_URL}"
  exit 0
fi

if [ "$#" -eq 2 ] && [ "$1" = "-fsSL" ]; then
  case "$2" in
    https://github.com/peasant-labs/peasant/releases.atom)
      if [ "${STUB_ATOM_FAIL:-0}" = "1" ]; then
        printf 'curl: (22) The requested URL returned error: 503\n' >&2
        exit 22
      fi
      cat "${STUB_ATOM_FILE}"
      exit 0
      ;;
    https://raw.githubusercontent.com/peasant-labs/homebrew-tap/main/Casks/peasant.rb)
      if [ "${STUB_CASK_FAIL:-0}" = "1" ]; then
        printf 'curl: (22) The requested URL returned error: 404\n' >&2
        exit 22
      fi
      cat "${STUB_CASK_FILE}"
      exit 0
      ;;
  esac
fi

printf 'STUB_CURL_ERROR: unexpected curl invocation:' >&2
printf ' %q' "$@" >&2
printf '\n' >&2
exit 99
EOF
chmod +x "${stub_bin}/curl"

write_atom_feed() {
  local out_file="$1"
  local tag="$2"
  local updated="$3"
  cat > "$out_file" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>tag:github.com,2008:https://github.com/peasant-labs/peasant/releases</id>
  <updated>${updated}</updated>
  <entry>
    <id>tag:github.com,2008:Repository/1321556788/${tag}</id>
    <updated>${updated}</updated>
    <link rel="alternate" type="text/html" href="https://github.com/peasant-labs/peasant/releases/tag/${tag}"/>
    <title>${tag}</title>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1321556788/v0.18.0</id>
    <updated>2023-11-10T00:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/peasant-labs/peasant/releases/tag/v0.18.0"/>
    <title>v0.18.0</title>
  </entry>
</feed>
EOF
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
now_before_boundary="1700003599"    # +59m59s (1s before grace boundary)
now_at_boundary="1700003600"        # +60m00s (exactly at grace boundary)
now_lagging="1700007200"            # +120 minutes

# 1. current (exit 0)
case_dir="${tmp_root}/current"
mkdir -p "$case_dir"
export STUB_REDIRECT_FAIL=0 STUB_ATOM_FAIL=0 STUB_CASK_FAIL=0
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.18.2"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.2"\nend\n' > "$STUB_CASK_FILE"
run_case "current" 0 "$now_lagging"
assert_contains "${case_dir}/stdout" "outcome=current source=0.18.2 tap=0.18.2" "current"
assert_line_count "${case_dir}/summary.md" 1 "current"
assert_contains "${case_dir}/summary.md" "current" "current"

# 2. within-grace (exit 0)
case_dir="${tmp_root}/within_grace"
mkdir -p "$case_dir"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "within_grace" 0 "$now_within_grace"
assert_contains "${case_dir}/stdout" "outcome=within-grace source=0.18.2 tap=0.18.1" "within_grace"
assert_line_count "${case_dir}/summary.md" 1 "within_grace"
assert_contains "${case_dir}/summary.md" "within-grace" "within_grace"

# 3. one second before grace boundary (within-grace, exit 0)
case_dir="${tmp_root}/before_grace_boundary"
mkdir -p "$case_dir"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "before_grace_boundary" 0 "$now_before_boundary"
assert_contains "${case_dir}/stdout" "outcome=within-grace source=0.18.2 tap=0.18.1" "before_grace_boundary"

# 4. exactly at grace boundary (lagging, exit 1)
case_dir="${tmp_root}/at_grace_boundary"
mkdir -p "$case_dir"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "at_grace_boundary" 1 "$now_at_boundary"
assert_contains "${case_dir}/stdout" "::error::" "at_grace_boundary"
assert_contains "${case_dir}/stdout" "lag=60m" "at_grace_boundary"
assert_contains "${case_dir}/stdout" "outcome=lagging" "at_grace_boundary"

# 5. lagging (exit 1, ::error:: with versions, release time, lag, fix)
case_dir="${tmp_root}/lagging"
mkdir -p "$case_dir"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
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

# 6. redirect is not a release tag (fail closed, exit 2)
case_dir="${tmp_root}/redirect_not_tag"
mkdir -p "$case_dir"
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases"
run_case "redirect_not_tag" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::redirect target" "redirect_not_tag"

# 7. empty redirect (fail closed, exit 2)
case_dir="${tmp_root}/redirect_empty"
mkdir -p "$case_dir"
export STUB_REDIRECT_URL=""
run_case "redirect_empty" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::redirect target" "redirect_empty"

# 8. malformed source tag in redirect (fail closed, exit 2)
case_dir="${tmp_root}/malformed_source"
mkdir -p "$case_dir"
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.18.2-alpha.1"
run_case "malformed_source" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::malformed or non-final release tag" "malformed_source"

# 9. tag missing from atom feed (fail closed, exit 2)
case_dir="${tmp_root}/missing_from_atom"
mkdir -p "$case_dir"
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.18.2"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.1" "$published_at"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "missing_from_atom" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::release tag v0.18.2 was not found" "missing_from_atom"

# 10. malformed updated timestamp in atom feed (fail closed, exit 2)
case_dir="${tmp_root}/malformed_updated"
mkdir -p "$case_dir"
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.18.2"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "not-a-timestamp"
printf 'cask "peasant" do\n  version "0.18.1"\nend\n' > "$STUB_CASK_FILE"
run_case "malformed_updated" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::malformed or unparseable <updated> timestamp" "malformed_updated"

# 11. malformed tap version (fail closed, exit 2)
case_dir="${tmp_root}/malformed_tap"
mkdir -p "$case_dir"
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.18.2"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  version "0.18.2-rc.1"\nend\n' > "$STUB_CASK_FILE"
run_case "malformed_tap" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::malformed or non-final semver version" "malformed_tap"

# 12. missing tap version line (fail closed, exit 2)
case_dir="${tmp_root}/missing_tap_version"
mkdir -p "$case_dir"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
printf 'cask "peasant" do\n  name "Peasant"\nend\n' > "$STUB_CASK_FILE"
run_case "missing_tap_version" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::expected exactly 1 version line" "missing_tap_version"

# 13. fetch failure on releases/latest redirect (exit 2)
case_dir="${tmp_root}/fetch_fail_redirect"
mkdir -p "$case_dir"
export STUB_REDIRECT_FAIL=1 STUB_ATOM_FAIL=0 STUB_CASK_FAIL=0
run_case "fetch_fail_redirect" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::failed to fetch latest release redirect" "fetch_fail_redirect"

# 14. fetch failure on releases.atom (exit 2)
case_dir="${tmp_root}/fetch_fail_atom"
mkdir -p "$case_dir"
export STUB_REDIRECT_FAIL=0 STUB_ATOM_FAIL=1 STUB_CASK_FAIL=0
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.18.2"
run_case "fetch_fail_atom" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::failed to fetch release feed" "fetch_fail_atom"

# 15. fetch failure on Casks/peasant.rb (exit 2)
case_dir="${tmp_root}/fetch_fail_cask"
mkdir -p "$case_dir"
export STUB_REDIRECT_FAIL=0 STUB_ATOM_FAIL=0 STUB_CASK_FAIL=1
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.18.2"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
write_atom_feed "$STUB_ATOM_FILE" "v0.18.2" "$published_at"
run_case "fetch_fail_cask" 2 "$now_lagging"
assert_contains "${case_dir}/stdout" "::error::failed to fetch Casks/peasant.rb" "fetch_fail_cask"

# 16. exact tag match when similar tags (v0.24.01, v10.24.0) are also in the feed
case_dir="${tmp_root}/exact_tag_match_among_similar"
mkdir -p "$case_dir"
export STUB_REDIRECT_FAIL=0 STUB_ATOM_FAIL=0 STUB_CASK_FAIL=0
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.24.0"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
cat > "$STUB_ATOM_FILE" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>tag:github.com,2008:https://github.com/peasant-labs/peasant/releases</id>
  <updated>${published_at}</updated>
  <entry>
    <id>tag:github.com,2008:Repository/1321556788/v0.24.01</id>
    <updated>2023-11-14T20:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/peasant-labs/peasant/releases/tag/v0.24.01"/>
    <title>v0.24.01</title>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1321556788/v10.24.0</id>
    <updated>2023-11-14T20:05:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/peasant-labs/peasant/releases/tag/v10.24.0"/>
    <title>v10.24.0</title>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1321556788/v0.24.0</id>
    <updated>${published_at}</updated>
    <link rel="alternate" type="text/html" href="https://github.com/peasant-labs/peasant/releases/tag/v0.24.0"/>
    <title>v0.24.0</title>
  </entry>
</feed>
EOF
printf 'cask "peasant" do\n  version "0.23.0"\nend\n' > "$STUB_CASK_FILE"
run_case "exact_tag_match_among_similar" 0 "$now_within_grace"
assert_contains "${case_dir}/stdout" "outcome=within-grace source=0.24.0 tap=0.23.0 published_at=${published_at} lag_minutes=30" "exact_tag_match_among_similar"

# 17. only similar tags (v0.24.01, v10.24.0) present, target v0.24.0 absent (fail closed, exit 2)
case_dir="${tmp_root}/similar_tags_only_fail_closed"
mkdir -p "$case_dir"
export STUB_REDIRECT_FAIL=0 STUB_ATOM_FAIL=0 STUB_CASK_FAIL=0
export STUB_REDIRECT_URL="https://github.com/peasant-labs/peasant/releases/tag/v0.24.0"
export STUB_ATOM_FILE="${case_dir}/releases.atom"
export STUB_CASK_FILE="${case_dir}/peasant.rb"
cat > "$STUB_ATOM_FILE" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <id>tag:github.com,2008:https://github.com/peasant-labs/peasant/releases</id>
  <updated>2023-11-14T20:05:00Z</updated>
  <entry>
    <id>tag:github.com,2008:Repository/1321556788/v0.24.01</id>
    <updated>2023-11-14T20:00:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/peasant-labs/peasant/releases/tag/v0.24.01"/>
    <title>v0.24.01</title>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1321556788/v10.24.0</id>
    <updated>2023-11-14T20:05:00Z</updated>
    <link rel="alternate" type="text/html" href="https://github.com/peasant-labs/peasant/releases/tag/v10.24.0"/>
    <title>v10.24.0</title>
  </entry>
</feed>
EOF
printf 'cask "peasant" do\n  version "0.23.0"\nend\n' > "$STUB_CASK_FILE"
run_case "similar_tags_only_fail_closed" 2 "$now_within_grace"
assert_contains "${case_dir}/stdout" "::error::release tag v0.24.0 was not found" "similar_tags_only_fail_closed"

printf 'PASS: all check-homebrew-tap-lag.sh tests passed\n'

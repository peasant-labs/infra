#!/usr/bin/env bash

set -euo pipefail

fetch_url() {
  local url="$1"
  local accept="$2"
  curl -fsSL -H "Accept: ${accept}" "$url"
}

write_summary() {
  local line="$1"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '%s\n' "$line" >> "$GITHUB_STEP_SUMMARY"
  fi
}

fail_closed() {
  local msg="$1"
  printf '::error::%s\n' "$msg"
  write_summary "Homebrew tap lag check failed: ${msg}"
  exit 2
}

for tool in curl jq date sed; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    fail_closed "required tool not found on PATH: ${tool}"
  fi
done

tap_repo="${TAP_REPO:-peasant-labs/homebrew-tap}"
source_repo="${SOURCE_REPO:-peasant-labs/peasant}"
grace_minutes="${GRACE_MINUTES:-60}"
now_epoch="${NOW:-$(date -u +%s)}"

if [[ ! "$grace_minutes" =~ ^[0-9]+$ ]]; then
  fail_closed "GRACE_MINUTES must be a non-negative integer, got: ${grace_minutes}"
fi

if [[ ! "$now_epoch" =~ ^[0-9]+$ ]]; then
  fail_closed "NOW must be epoch seconds (non-negative integer), got: ${now_epoch}"
fi

for repo_var in tap_repo source_repo; do
  if [[ ! "${!repo_var}" =~ ^[^/[:space:]]+/[^/[:space:]]+$ ]]; then
    fail_closed "invalid repository slug for ${repo_var}: ${!repo_var}"
  fi
done

compare_semver() {
  local a="$1"
  local b="$2"
  local a_maj a_min a_pat b_maj b_min b_pat
  IFS='.' read -r a_maj a_min a_pat <<<"$a"
  IFS='.' read -r b_maj b_min b_pat <<<"$b"
  if ((10#$a_maj < 10#$b_maj)); then echo -1; return; fi
  if ((10#$a_maj > 10#$b_maj)); then echo 1; return; fi
  if ((10#$a_min < 10#$b_min)); then echo -1; return; fi
  if ((10#$a_min > 10#$b_min)); then echo 1; return; fi
  if ((10#$a_pat < 10#$b_pat)); then echo -1; return; fi
  if ((10#$a_pat > 10#$b_pat)); then echo 1; return; fi
  echo 0
}

release_url="https://api.github.com/repos/${source_repo}/releases/latest"
if ! release_json="$(fetch_url "$release_url" "application/vnd.github+json")"; then
  fail_closed "failed to fetch latest release from ${release_url}; verify network connectivity and GitHub API availability"
fi

if ! printf '%s' "$release_json" | jq -e 'type == "object"' >/dev/null 2>&1; then
  fail_closed "unexpected JSON response from ${release_url}"
fi

is_draft="$(printf '%s' "$release_json" | jq -r '.draft // false')"
is_prerelease="$(printf '%s' "$release_json" | jq -r '.prerelease // false')"
if [ "$is_draft" != "false" ] || [ "$is_prerelease" != "false" ]; then
  fail_closed "latest release on ${source_repo} is not a final release (draft=${is_draft}, prerelease=${is_prerelease})"
fi

source_tag="$(printf '%s' "$release_json" | jq -r '.tag_name // empty')"
published_at="$(printf '%s' "$release_json" | jq -r '.published_at // empty')"

source_version="${source_tag#v}"
if [[ ! "$source_version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  fail_closed "malformed or non-final release tag from ${source_repo}: ${source_tag:-<empty>}"
fi

if [ -z "$published_at" ] || ! published_epoch="$(date -u -d "$published_at" +%s 2>/dev/null)"; then
  fail_closed "missing or unparseable published_at from ${source_repo}: ${published_at:-<empty>}"
fi

cask_url="https://api.github.com/repos/${tap_repo}/contents/Casks/peasant.rb"
if ! cask_content="$(fetch_url "$cask_url" "application/vnd.github.raw")"; then
  fail_closed "failed to fetch Casks/peasant.rb from ${cask_url}; verify the tap repository and cask path"
fi

mapfile -t tap_versions < <(printf '%s\n' "$cask_content" | sed -nE 's/^[[:space:]]*version[[:space:]]+"([^"]+)"[[:space:]]*$/\1/p')
if [ "${#tap_versions[@]}" -ne 1 ]; then
  fail_closed "expected exactly 1 version line in ${tap_repo}/Casks/peasant.rb, found ${#tap_versions[@]}"
fi

tap_version="${tap_versions[0]}"
if [[ ! "$tap_version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  fail_closed "malformed or non-final semver version in ${tap_repo}/Casks/peasant.rb: ${tap_version}"
fi

cmp="$(compare_semver "$tap_version" "$source_version")"
if [ "$cmp" -ge 0 ]; then
  outcome="current"
else
  lag_seconds=$((now_epoch - published_epoch))
  grace_seconds=$((grace_minutes * 60))
  if [ "$lag_seconds" -lt "$grace_seconds" ]; then
    outcome="within-grace"
  else
    outcome="lagging"
  fi
fi

case "$outcome" in
  current)
    printf 'outcome=current source=%s tap=%s\n' "$source_version" "$tap_version"
    write_summary "Homebrew tap lag check: current (tap \`${tap_version}\`, latest \`${source_tag}\`)."
    exit 0
    ;;
  within-grace)
    lag_minutes=$((lag_seconds / 60))
    printf 'outcome=within-grace source=%s tap=%s published_at=%s lag_minutes=%s grace_minutes=%s\n' \
      "$source_version" "$tap_version" "$published_at" "$lag_minutes" "$grace_minutes"
    write_summary "Homebrew tap lag check: within-grace (tap \`${tap_version}\`, latest \`${source_tag}\`, published \`${published_at}\`, lag ${lag_minutes}m < grace ${grace_minutes}m)."
    exit 0
    ;;
  lagging)
    lag_minutes=$((lag_seconds / 60))
    printf '::error::Homebrew tap %s is behind %s: tap=%s, latest=%s (%s), published_at=%s, lag=%sm (grace=%sm). Fix: check the tap'\''s publish-cask runs at https://github.com/%s/actions/workflows/publish-cask.yml\n' \
      "$tap_repo" "$source_repo" "$tap_version" "$source_tag" "$source_version" "$published_at" "$lag_minutes" "$grace_minutes" "$tap_repo"
    printf 'outcome=lagging source=%s tap=%s published_at=%s lag_minutes=%s grace_minutes=%s\n' \
      "$source_version" "$tap_version" "$published_at" "$lag_minutes" "$grace_minutes"
    write_summary "Homebrew tap lag check: lagging (tap \`${tap_version}\`, latest \`${source_tag}\`, published \`${published_at}\`, lag ${lag_minutes}m >= grace ${grace_minutes}m; check https://github.com/${tap_repo}/actions/workflows/publish-cask.yml)."
    exit 1
    ;;
esac

#!/usr/bin/env bash

set -euo pipefail

fetch() {
  local mode="$1"
  local url="$2"
  case "$mode" in
    body)
      curl -fsSL "$url"
      ;;
    redirect)
      curl -fsS -o /dev/null -w '%{redirect_url}' "$url"
      ;;
    *)
      fail_closed "internal error: unsupported fetch mode: ${mode}"
      ;;
  esac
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

for tool in curl perl date sed; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    fail_closed "required tool not found on PATH: ${tool}"
  fi
done

tap_repo="${TAP_REPO:-peasant-labs/homebrew-tap}"
tap_ref="${TAP_REF:-main}"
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

if [[ ! "$tap_ref" =~ ^[A-Za-z0-9._/-]+$ ]] || [[ "$tap_ref" == *".."* ]]; then
  fail_closed "invalid TAP_REF: ${tap_ref}"
fi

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

latest_url="https://github.com/${source_repo}/releases/latest"
if ! redirect_url="$(fetch redirect "$latest_url")"; then
  fail_closed "failed to fetch latest release redirect from ${latest_url}; verify network connectivity and repository path"
fi

expected_prefix="https://github.com/${source_repo}/releases/tag/"
if [[ "$redirect_url" != "${expected_prefix}"* ]]; then
  fail_closed "redirect target from ${latest_url} is not a release tag URL: ${redirect_url:-<empty>}"
fi

source_tag="${redirect_url#"${expected_prefix}"}"
if [[ "$source_tag" == *"/"* ]] || [[ "$source_tag" == *"?"* ]] || [[ "$source_tag" == *"#"* ]]; then
  fail_closed "redirect target from ${latest_url} is not a bare release tag URL: ${redirect_url}"
fi

source_version="${source_tag#v}"
if [[ ! "$source_version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  fail_closed "malformed or non-final release tag from ${latest_url}: ${source_tag:-<empty>}"
fi

atom_url="https://github.com/${source_repo}/releases.atom"
if ! atom_xml="$(fetch body "$atom_url")"; then
  fail_closed "failed to fetch release feed from ${atom_url}; verify network connectivity and repository path"
fi

atom_rc=0
published_at="$(
  printf '%s' "$atom_xml" | perl -e '
    use strict;
    use warnings;
    my ($repo, $tag) = @ARGV;
    my $xml = do { local $/; <STDIN> };
    $xml = "" unless defined $xml;
    my $want_href = "https://github.com/$repo/releases/tag/$tag";
    my @matches;
    while ($xml =~ m{<entry\b[^>]*>(.*?)</entry>}sg) {
      my $entry = $1;
      $entry =~ s{<content\b[^>]*>.*?</content>}{}sg;
      my $matched = 0;
      if ($entry =~ m{<link\b[^>]*\bhref="\Q$want_href\E"}s || $entry =~ m{<link\b[^>]*\bhref=\x27\Q$want_href\E\x27}s) {
        $matched = 1;
      } elsif ($entry =~ m{<id\b[^>]*>([^<]*)</id>}s) {
        my $id = $1;
        $id =~ s/^\s+|\s+$//g;
        $matched = 1 if $id =~ m{/\Q$tag\E\z};
      }
      if ($matched) {
        if ($entry =~ m{<updated\b[^>]*>([^<]*)</updated>}s) {
          my $u = $1;
          $u =~ s/^\s+|\s+$//g;
          push @matches, $u;
        } else {
          push @matches, "";
        }
      }
    }
    exit 10 if @matches == 0;
    exit 11 if @matches > 1;
    exit 12 if length($matches[0]) == 0;
    print "$matches[0]\n";
  ' "$source_repo" "$source_tag"
)" || atom_rc=$?

if [ "$atom_rc" -eq 10 ]; then
  fail_closed "release tag ${source_tag} was not found in ${atom_url}"
elif [ "$atom_rc" -eq 11 ]; then
  fail_closed "multiple entries for release tag ${source_tag} found in ${atom_url}"
elif [ "$atom_rc" -eq 12 ]; then
  fail_closed "missing or empty <updated> timestamp for ${source_tag} in ${atom_url}"
elif [ "$atom_rc" -ne 0 ]; then
  fail_closed "failed to parse ${atom_url} for release tag ${source_tag}"
fi

if [[ ! "$published_at" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$ ]] \
  || ! published_epoch="$(date -u -d "$published_at" +%s 2>/dev/null)"; then
  fail_closed "malformed or unparseable <updated> timestamp for ${source_tag} in ${atom_url}: ${published_at:-<empty>}"
fi

cask_url="https://raw.githubusercontent.com/${tap_repo}/${tap_ref}/Casks/peasant.rb"
if ! cask_content="$(fetch body "$cask_url")"; then
  fail_closed "failed to fetch Casks/peasant.rb from ${cask_url}; verify the tap repository, ref, and cask path"
fi

mapfile -t tap_versions < <(printf '%s\n' "$cask_content" | sed -nE 's/^[[:space:]]*version[[:space:]]+"([^"]+)"[[:space:]]*$/\1/p')
if [ "${#tap_versions[@]}" -ne 1 ]; then
  fail_closed "expected exactly 1 version line in ${tap_repo}@${tap_ref}/Casks/peasant.rb, found ${#tap_versions[@]}"
fi

tap_version="${tap_versions[0]}"
if [[ ! "$tap_version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  fail_closed "malformed or non-final semver version in ${tap_repo}@${tap_ref}/Casks/peasant.rb: ${tap_version}"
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

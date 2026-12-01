#!/usr/bin/env bash
# Publishes paper-feed.apk as release $TAG (v<run number>) and points latest at the newest published
# release with an APK, so runs that publish out of order end with latest on the newest. Safe to
# rerun after a stop at any step: it finds the release, draft or not, by listing every release,
# uploads the APK while the release lacks a non-empty one, publishes it by its ID only then, and
# exits only once the release reads as published with its APK and latest is this release or newer.
# Latest never moves backwards, and drafts of other tags stay as they are. A failed lookup fails the
# run instead of reading as "no release". Reads can trail a write by a few seconds, so each check
# after a write looks again for up to 30 s. The list can show a release published seconds ago as a
# draft, so a newer release is checked by its ID, and latest is read from its own endpoint.
set -euo pipefail

: "${TAG:?}" "${GITHUB_REPOSITORY:?}" "${GITHUB_SHA:?}"
number=${TAG#v}
[[ "$number" =~ ^[0-9]+$ ]] || { echo "Tag $TAG is not v<number>."; exit 1; }
[[ -s paper-feed.apk ]] || { echo "paper-feed.apk is missing or empty."; exit 1; }
repo=repos/$GITHUB_REPOSITORY

releases() {
  gh api --paginate "$repo/releases?per_page=100" \
    --jq '.[] | {id, tag: .tag_name, draft, prerelease, assets: [.assets[] | {name, size, state}]}'
}

this_release() {
  local all
  all=$(releases) || return
  jq -c --arg tag "$TAG" 'select(.tag == $tag)' <<<"$all"
}

has_apk='any(.assets[]; .name == "paper-feed.apk" and .state == "uploaded" and .size > 0)'

# Runs "$@" until it succeeds, giving up after 10 tries 3 s apart.
settle() {
  local looks=0
  until "$@"; do
    (( ++looks < 10 )) || return 1
    sleep "${SETTLE_SECONDS:-3}"
  done
}

# Prints the release once the list shows it passing the jq check $1.
listed_release() {
  local release
  release=$(this_release) || return
  [[ -n "$release" ]] && jq -e "$1" <<<"$release" >/dev/null && echo "$release"
}

# Prints the number of the release GitHub marks latest: 0 when there is none or its tag is not v<number>.
latest_number() {
  local out
  if out=$(gh api "$repo/releases/latest" --jq .tag_name 2>&1); then
    if [[ "$out" =~ ^v([0-9]+)$ ]]; then echo "${BASH_REMATCH[1]}"; else echo 0; fi
  elif [[ "$out" == *"HTTP 404"* ]]; then
    echo 0
  else
    echo "$out" >&2
    return 1
  fi
}

published_with_apk() {
  local state
  state=$(gh api "$repo/releases/$id" --jq "(.draft | not) and $has_apk") || return
  [[ "$state" == true ]]
}

latest_at_least() {
  local latest
  latest=$(latest_number) || return
  (( latest >= $1 ))
}

release=$(this_release)
if [[ -z "$release" ]]; then
  gh release create "$TAG" --draft --target "$GITHUB_SHA" --title "Paper Feed $TAG" \
    --notes "Built from ${GITHUB_SHA::7} by run $number. Install paper-feed.apk on the Boox; it updates over earlier builds."
  release=$(settle listed_release true) || { echo "Release $TAG is not listed 30 s after it was created."; exit 1; }
fi
id=$(jq -r .id <<<"$release")

if ! jq -e "$has_apk" <<<"$release" >/dev/null; then
  gh release upload "$TAG" paper-feed.apk --clobber
  release=$(settle listed_release "$has_apk") || { echo "Release $TAG still lists no non-empty paper-feed.apk."; exit 1; }
fi

# Publishing makes a release latest unless told otherwise, and only the check below may do that.
if jq -e '.draft' <<<"$release" >/dev/null; then
  gh api -X PATCH "$repo/releases/$id" -F draft=false -f make_latest=false --silent
fi

# Only a release that reads as published with its APK may be latest.
settle published_with_apk || { echo "Release $TAG does not read as published with a non-empty paper-feed.apk."; exit 1; }

# Latest goes to the newest published release with an APK: this one, or a newer one. The list can
# show a release published seconds ago as a draft, so each newer release is read by its ID.
target=$id target_number=$number
newer=$(releases | jq -r --argjson number "$number" 'select((.prerelease | not) and (.tag | test("^v[0-9]+$")))
  | (.tag | ltrimstr("v") | tonumber) as $n | select($n > $number) | "\($n) \(.id)"' | sort -rn)
while read -r candidate_number candidate_id; do
  [[ -n "$candidate_number" ]] || continue
  state=$(gh api "$repo/releases/$candidate_id" --jq "(.draft | not) and $has_apk")
  if [[ "$state" == true ]]; then
    target=$candidate_id target_number=$candidate_number
    break
  fi
done <<<"$newer"

# Read latest only now, so it is as fresh as it can be when it decides whether to promote.
latest=$(latest_number)
if (( latest < target_number )); then
  gh api -X PATCH "$repo/releases/$target" -f make_latest=true --silent
  latest=$target_number
fi
(( latest == number )) || echo "v$latest is newer than $TAG, so latest names it."

settle latest_at_least "$latest" || { echo "Latest still names a release older than v$latest."; exit 1; }
echo "Release $TAG is published, and latest is v$(latest_number)."

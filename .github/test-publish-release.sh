#!/usr/bin/env bash
# Runs publish-release.sh against a fake gh that keeps releases in a JSON file, once per way a
# release run can be found: the first in the repo, the next after latest, stranded as a draft, with
# an empty asset, already published, older than latest, behind a newer release that never became
# latest or that still lists as a draft while latest lags, with reads that trail writes, with latest
# that never moves, with a failing lookup, and with an empty APK.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
cat >"$work/bin/gh" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
echo "gh $*" >>"$FAKE_GH_LOG"
state=$FAKE_GH_STATE
update() { local next; next=$(jq "$@" "$state"); echo "$next" >"$state"; }
countdown() { echo "[(.$1 // 0) - 1, 0] | max"; }
lag=${FAKE_GH_LAG:-0}
by_id() { jq -c --argjson id "$1" '.releases[] | select(.id == $id)' "$state"; }
case "$1 ${2:-}" in
  "api --paginate")
    [[ -z "${FAKE_GH_FAIL_LIST:-}" ]] || { echo "gh: Bad Gateway (HTTP 502)" >&2; exit 1; }
    # A write shows up in the list only after FAKE_GH_LAG more listings, like a lagging read replica.
    # A release with list_draft lists as a draft for that many listings after it was published.
    jq -c '[.releases[] | select((.lag // 0) == 0)
      | if (.asset_lag // 0) > 0 then .assets = .old_assets else . end
      | if (.list_draft // 0) > 0 then .draft = true else . end]'" | $5" "$state"
    update ".releases |= map(.lag = ($(countdown lag)) | .asset_lag = ($(countdown asset_lag)) | .list_draft = ($(countdown list_draft)))" ;;
  "api -X")
    # gh api -X PATCH repos/<owner>/<repo>/releases/<id> [-F draft=false] [-f make_latest=true|false] --silent
    id=${4##*/}
    release=$(by_id "$id")
    [[ -n "$release" ]] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    tag=$(jq -r .tag_name <<<"$release")
    publish="" make_latest=""
    for field in "${@:5}"; do
      case $field in
        draft=false) publish=1 ;;
        make_latest=*) make_latest=${field#make_latest=} ;;
      esac
    done
    if [[ -n "$publish" ]]; then
      update --argjson id "$id" --argjson lag "$lag" '(.releases[] | select(.id == $id)) |= (.draft = false | .list_draft = $lag)'
      # Like GitHub, publishing a draft makes it latest unless make_latest says otherwise.
      [[ -n "$make_latest" ]] || make_latest=$(jq -r 'if .draft then "true" else "false" end' <<<"$release")
    fi
    if [[ "$make_latest" == true ]]; then
      [[ $(by_id "$id" | jq .draft) == false ]] || { echo "gh: Validation Failed (HTTP 422)" >&2; exit 1; }
      [[ -n "${FAKE_GH_LATEST_STUCK:-}" ]] ||
        update --arg tag "$tag" --argjson lag "$lag" '.old_latest = .latest | .latest = $tag | .latest_lag = $lag'
    fi ;;
  "api "*/releases/latest)
    shown=$(jq -r 'if (.latest_lag // 0) > 0 then .old_latest else .latest end // ""' "$state")
    update ".latest_lag = ($(countdown latest_lag))"
    [[ -n "$shown" ]] || { echo '{"message": "Not Found"}'; echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    jq -rn --arg tag "$shown" '{tag_name: $tag}'" | $4" ;;
  "api "*/releases/[0-9]*)
    release=$(by_id "${2##*/}")
    [[ -n "$release" ]] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
    jq -rc "$4" <<<"$release" ;;
  "release create")
    update --arg tag "$3" --argjson lag "$lag" \
      '.releases += [{id: ([.releases[].id] | max + 1), tag_name: $tag, draft: true, prerelease: false, assets: [], lag: $lag}]' ;;
  "release upload")
    size=$(stat -c %s "$4")
    update --arg tag "$3" --arg name "$(basename "$4")" --argjson size "$size" --argjson lag "$lag" \
      '(.releases[] | select(.tag_name == $tag)) |= (.old_assets = .assets | .asset_lag = $lag
        | .assets = ([.assets[] | select(.name != $name)] + [{name: $name, size: $size, state: "uploaded"}]))' ;;
  *) echo "fake gh: unexpected $*" >&2; exit 2 ;;
esac
FAKE
chmod +x "$work/bin/gh"

failures=0
# scenario <name> <releases JSON, ids taken from their order> <latest tag, or a JSON object of top-level state>
#   <apk bytes> <fail list?> <expected exit> <expected jq check on the end state>
#   <expected gh calls, grep -c pattern=count;...> [read lag] [latest stuck?]
scenario() {
  local name=$1 releases=$2 latest=$3 bytes=$4 fail_list=$5 want_exit=$6 check=$7 calls=$8 lag=${9:-0} stuck=${10:-}
  local dir="$work/$name"
  mkdir "$dir"
  local top
  if [[ "$latest" == "{"* ]]; then top=$latest; else top=$(jq -nc --arg latest "$latest" '{latest: $latest}'); fi
  jq -n --argjson releases "$releases" --argjson top "$top" \
    '{releases: ($releases | to_entries | map({id: (.key + 1)} + .value))} + $top' >"$dir/state.json"
  head -c "$bytes" /dev/zero >"$dir/paper-feed.apk"
  : >"$dir/gh.log"
  local got=0
  (cd "$dir" && PATH="$work/bin:$PATH" FAKE_GH_STATE="$dir/state.json" FAKE_GH_LOG="$dir/gh.log" FAKE_GH_FAIL_LIST="$fail_list" \
    FAKE_GH_LAG="$lag" FAKE_GH_LATEST_STUCK="$stuck" SETTLE_SECONDS=0 TAG=v5 GITHUB_REPOSITORY=owner/paper-feed \
    GITHUB_SHA=0123456789abcdef bash "$here/publish-release.sh" >"$dir/out.log" 2>&1) || got=$?
  local ok=1
  [[ "$got" == "$want_exit" ]] || { echo "  exit $got, wanted $want_exit"; ok=0; }
  jq -e "$check" "$dir/state.json" >/dev/null || { echo "  end state fails: $check"; jq -c . "$dir/state.json"; ok=0; }
  local spec pattern count actual
  IFS=';' read -ra spec <<<"$calls"
  for pair in "${spec[@]}"; do
    pattern=${pair%=*}; count=${pair##*=}
    actual=$(grep -c -- "$pattern" "$dir/gh.log" || true)
    [[ "$actual" == "$count" ]] || { echo "  '$pattern' ran $actual times, wanted $count"; ok=0; }
  done
  if (( ok )); then echo "ok   $name"; else echo "FAIL $name"; sed 's/^/  | /' "$dir/out.log" "$dir/gh.log"; failures=$((failures + 1)); fi
}

apk='{"name": "paper-feed.apk", "size": 100, "state": "uploaded"}'
v4="{\"tag_name\": \"v4\", \"draft\": false, \"prerelease\": false, \"assets\": [$apk]}"
v5_draft="{\"tag_name\": \"v5\", \"draft\": true, \"prerelease\": false, \"assets\": [$apk]}"
v5_published="{\"tag_name\": \"v5\", \"draft\": false, \"prerelease\": false, \"assets\": [$apk]}"
v7="{\"tag_name\": \"v7\", \"draft\": false, \"prerelease\": false, \"assets\": [$apk]}"
v9_draft='{"tag_name": "v9", "draft": true, "prerelease": false, "assets": []}'
v5_ready='.releases[] | select(.tag_name == "v5") | .draft == false and any(.assets[]; .name == "paper-feed.apk" and .size > 0)'
one_v5='([.releases[] | select(.tag_name == "v5")] | length) == 1'
v9_untouched='.releases[] | select(.tag_name == "v9") | .draft and .assets == []'

scenario fresh "[]" "" 100 "" 0 "($v5_ready) and $one_v5 and .latest == \"v5\"" \
  "release create=1;release upload=1;-F draft=false -f make_latest=false=1;make_latest=true=1"
scenario next "[$v4]" v4 100 "" 0 "($v5_ready) and $one_v5 and .latest == \"v5\"" \
  "release create=1;release upload=1;-F draft=false -f make_latest=false=1;make_latest=true=1"
scenario stranded-draft "[$v4, $v5_draft]" v4 100 "" 0 "($v5_ready) and $one_v5 and .latest == \"v5\"" \
  "release create=0;release upload=0;-F draft=false=1;make_latest=true=1"
scenario empty-asset "[$v4, {\"tag_name\": \"v5\", \"draft\": true, \"prerelease\": false, \"assets\": [{\"name\": \"paper-feed.apk\", \"size\": 0, \"state\": \"uploaded\"}]}]" v4 100 "" 0 \
  "($v5_ready) and .latest == \"v5\"" "release upload=1;-F draft=false=1"
scenario published-without-apk "[$v4, {\"tag_name\": \"v5\", \"draft\": false, \"prerelease\": false, \"assets\": []}]" v4 100 "" 0 \
  "($v5_ready) and .latest == \"v5\"" "release create=0;release upload=1;-F draft=false=0"
scenario published-before-latest "[$v4, $v5_published]" v4 100 "" 0 "($v5_ready) and .latest == \"v5\"" \
  "release create=0;release upload=0;-F draft=false=0;make_latest=true=1"
scenario fully-published-rerun "[$v4, $v5_published]" v5 100 "" 0 "($v5_ready) and .latest == \"v5\"" \
  "release create=0;release upload=0;-X PATCH=0"
scenario older-than-latest "[$v7, $v9_draft]" v7 100 "" 0 "($v5_ready) and ($v9_untouched) and .latest == \"v7\"" \
  "make_latest=true=0"
scenario newer-never-made-latest "[$v4, $v7, $v9_draft]" v4 100 "" 0 "($v5_ready) and ($v9_untouched) and .latest == \"v7\"" \
  "releases/2 -f make_latest=true=1;make_latest=true=1"
# v7 was published and made latest a moment ago: the list still shows it as a draft, and latest still names v4.
scenario newer-still-lists-as-draft "[$v4, $(jq -c '.list_draft = 99' <<<"$v7"), $v5_draft]" \
  '{"latest": "v7", "old_latest": "v4", "latest_lag": 99}' 100 "" 0 "($v5_ready) and .latest == \"v7\"" \
  "-F draft=false=1;releases/3 -f make_latest=true=0"
scenario lagging-reads "[$v4]" v4 100 "" 0 "($v5_ready) and $one_v5 and .latest == \"v5\"" \
  "release create=1;release upload=1;-F draft=false=1;make_latest=true=1" 3
scenario latest-never-moves "[$v4]" v4 100 "" 1 "($v5_ready) and .latest == \"v4\"" "make_latest=true=1" 0 1
scenario failed-lookup "[$v4]" v4 100 1 1 '(.releases | length) == 1 and .latest == "v4"' "release create=0;-X PATCH=0"
scenario empty-apk "[$v4]" v4 0 "" 1 '(.releases | length) == 1' "gh api=0"

(( failures == 0 )) || { echo "$failures scenario(s) failed"; exit 1; }
echo "all release scenarios pass"

#!/usr/bin/env bash
# Gives a running godepot the settings of a JSON file, one call of the API for each thing (docs/settings.md): what the scripts of the real clients set up with.
#   tools/test/apply.sh <godepot program> <base address> <file>
# The file has the lists "repositories", "grants", "issuers" and "trusts" and the objects "ldap" and "server", each left out when there is none. It makes an admin account of its own for the calls
# (the program is given the same GODEPOT_* settings as the one that serves). Needs curl and jq.
set -euo pipefail
bin=$1 base=$2 file=$3
admin="apply-$RANDOM$RANDOM"
"$bin" new-account "$admin" -admin >/dev/null 2>&1
token="$("$bin" new-token "$admin" -life 1h -repositories '*' -actions admin 2>/dev/null)"

put() { # address, body
  out="$(curl -s -w '\n%{http_code}' -X PUT -H "Authorization: Bearer $token" --data-binary "$2" "$base/api/v1/$1")"
  [ "${out##*$'\n'}" = 200 ] || { echo "apply: PUT $1: $out" >&2; exit 1; }
}
named() { jq -r '.name' <<<"$1"; }
seg() { jq -rn --arg s "$1" '$s|@uri'; }
each() { jq -c "$1" "$file"; }

for o in server ldap; do
  body="$(each ".$o // empty")"
  [ -z "$body" ] || put "$o" "$body"
done
# a group comes after what it holds
while read -r r; do put "repositories/$(named "$r")" "$r"; done < <(each '(.repositories // []) | (map(select(.kind != "group")) + map(select(.kind == "group")))[]')
while read -r i; do put "issuers/$(named "$i")" "$i"; done < <(each '.issuers // [] | .[]')
while read -r t; do put "trusts/$(named "$t")" "$t"; done < <(each '.trusts // [] | to_entries[] | .value + {name: (.value.name // "trust\(.key + 1)")}')
while read -r g; do
  who="$(jq -r 'if .group then "groups" else "accounts" end' <<<"$g")"
  put "$who/$(seg "$(jq -r '.of' <<<"$g")")/rights" "$(jq -c '{rights: .rights}' <<<"$g")"
done < <(each '.grants // [] | group_by([.account, .group])[] | {group: .[0].group, of: (.[0].group // .[0].account), rights: map(del(.account, .group))}')

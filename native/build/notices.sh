#!/usr/bin/env bash
# Assemble notices for the modules used by this executable, including its embedded Git library.
set -euo pipefail
cat ../LICENSE "$(go env GOROOT)/LICENSE" "$(pkg-config --variable=prefix libgit2)/libgit2-notices.txt"
go list -deps -f '{{with .Module}}{{.Path}} {{.Dir}}{{end}}' "$1" | LC_ALL=C sort -u |
while read -r name dir; do
  [[ -n "$dir" && -d "$dir" ]] || continue
  for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
    if [[ -f "$f" ]]; then printf '\n%s — %s\n\n' "$name" "${f##*/}"; cat "$f"; fi
  done
done

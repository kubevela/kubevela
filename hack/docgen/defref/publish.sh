#!/usr/bin/env bash
# publish.sh: generates the definition and provider reference for the KubeVela docs and the standalone workflow docs,
# and pushes it to the docs-site branch, which the docs site fetches when it builds. The branch holds one commit, the
# generated pages: KubeVela's lines as <minor>/, workflow's as workflow/<minor>/. Each run replaces it.
#
#   hack/docgen/defref/publish.sh [--dry-run]
#
# Run from kubevela's root with every tag fetched, beside kubevela/workflow and kubevela/pkg checkouts with theirs
# (DEFREF_WORKFLOW_DIR and DEFREF_PKG_DIR, default ../workflow and ../pkg). The next docs are generated from each
# checkout's HEAD. --dry-run generates and stops before the push. Prints the generator's summaries, and the commit
# pushed.
set -euo pipefail

dry_run=false
case "${1:-}" in
  "") ;;
  --dry-run) dry_run=true ;;
  *) echo "publish.sh: unknown argument $1 (usage: publish.sh [--dry-run])" >&2; exit 2 ;;
esac
[ $# -le 1 ] || { echo "publish.sh: one argument at most (usage: publish.sh [--dry-run])" >&2; exit 2; }
root=$(git rev-parse --show-toplevel)
workflow=${DEFREF_WORKFLOW_DIR:-$root/../workflow}
pkg=${DEFREF_PKG_DIR:-$root/../pkg}
branch=${DEFREF_BRANCH:-docs-site}
remote=${DEFREF_REMOTE:-origin}

for d in "$workflow" "$pkg"; do
  git -C "$d" rev-parse --git-dir >/dev/null 2>&1 ||
    { echo "publish.sh: no checkout at $d (set DEFREF_WORKFLOW_DIR / DEFREF_PKG_DIR)" >&2; exit 1; }
done
[ -n "$(git -C "$root" tag -l 'v1.*' | head -1)" ] && [ -n "$(git -C "$workflow" tag -l 'v0.*' | head -1)" ] ||
  { echo "publish.sh: no release tags in kubevela or workflow; fetch them first (git fetch --tags)" >&2; exit 1; }

out=$(mktemp -d)
trap 'rm -rf "${out:?}"' EXIT
cd "$root"
go run ./hack/docgen/defref -repo . -workflow-repo "$workflow" -pkg-repo "$pkg" -next HEAD -out "$out/site" | grep -E '^(v[0-9.]+|next): [0-9]+ pages|^known issues'
go run ./hack/docgen/defref -project workflow -repo "$workflow" -pkg-repo "$pkg" -next HEAD -out "$out/site/workflow" | grep -E '^(v[0-9.]+|next): [0-9]+ pages'

pages=$(find "$out/site" -name '*.md' | wc -l | tr -d ' ')
if $dry_run; then
  echo "publish.sh: dry run, $pages pages in $out/site, not pushed"
  trap - EXIT
  exit 0
fi

# One commit on an empty history: the branch is build output, not something to review or merge.
git -C "$out/site" init -q -b "$branch"
git -C "$out/site" add -A
git -C "$out/site" -c user.name="${GIT_AUTHOR_NAME:-github-actions[bot]}" \
  -c user.email="${GIT_AUTHOR_EMAIL:-41898282+github-actions[bot]@users.noreply.github.com}" \
  commit -q -m "Definition reference from kubevela $(git -C "$root" rev-parse --short HEAD), workflow $(git -C "$workflow" rev-parse --short HEAD)"
commit=$(git -C "$out/site" rev-parse HEAD)
# Pushed from kubevela's own checkout, which holds the credentials (actions/checkout keeps them in its config).
git -C "$root" fetch -q "$out/site" "$commit"
git -C "$root" push -q --force "$remote" "${commit}:refs/heads/${branch}"
echo "publish.sh: pushed $pages pages as $(git -C "$root" rev-parse --short "$commit") to ${branch}"

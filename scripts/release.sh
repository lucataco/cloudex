#!/usr/bin/env bash
# Cut a Cloudex release: tag main, watch the Release workflow, sync and publish
# cloudex-web docs, and approve the npm stage when the TypeScript SDK bumped.
#
#   scripts/release.sh v0.2.5 "short release summary"
#   scripts/release.sh v0.2.5 --dry-run
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/release.sh <vX.Y.Z> [message] [options]

Options:
  --web-dir DIR   path to the cloudex-web repo (default: ../cloudex-web)
  --skip-docs     do not sync or push cloudex-web
  --skip-npm      do not run npm stage approve
  --dry-run       validate preconditions and print what would run
  -h, --help      show this help
EOF
}

VERSION=""
MESSAGE=""
WEB_DIR=""
SKIP_DOCS=0
SKIP_NPM=0
DRY_RUN=0

while [[ $# -gt 0 ]]; do
	case $1 in
	--web-dir) WEB_DIR=$2; shift 2 ;;
	--skip-docs) SKIP_DOCS=1; shift ;;
	--skip-npm) SKIP_NPM=1; shift ;;
	--dry-run) DRY_RUN=1; shift ;;
	-h | --help) usage; exit 0 ;;
	-*) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
	*)
		if [[ -z $VERSION ]]; then
			VERSION=$1
		elif [[ -z $MESSAGE ]]; then
			MESSAGE=$1
		else
			echo "unexpected argument: $1" >&2; usage >&2; exit 2
		fi
		shift
		;;
	esac
done

[[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "version must look like v0.2.5 (got: ${VERSION:-empty})" >&2; exit 2; }
SEMVER=${VERSION#v}
MESSAGE=${MESSAGE:-"Release $VERSION"}

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WEB_DIR=${WEB_DIR:-"$ROOT/../cloudex-web"}

say() { printf '\n== %s\n' "$*"; }
run() {
	if [[ $DRY_RUN == 1 ]]; then
		printf '[dry-run] %s\n' "$*"
	else
		"$@"
	fi
}

cd "$ROOT"

say "1. verify cloudex main and versions"
git fetch -q origin
[[ $(git rev-parse --abbrev-ref HEAD) == main ]] || { echo "checkout main first" >&2; exit 1; }
[[ -z $(git status --porcelain) ]] || { echo "cloudex working tree is dirty; commit or stash first" >&2; exit 1; }
[[ $(git rev-parse main) == $(git rev-parse origin/main) ]] || { echo "local main differs from origin/main; push main first" >&2; exit 1; }

SDK_VERSION=$(node -p 'require("./packages/sdk/package.json").version')
PY_VERSION=$(sed -n 's/^__version__ = "\([^"]*\)"/\1/p' python/src/cloudex/__init__.py)
echo "cloudex tag: $VERSION (TS SDK: $SDK_VERSION, Python SDK: ${PY_VERSION:-unknown})"

say "2. tag $VERSION on origin/main"
if git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null; then
	echo "tag $VERSION already exists locally"
else
	run git tag -a "$VERSION" -m "$MESSAGE" origin/main
fi
run git push origin "refs/tags/$VERSION"

say "3. wait for the Release workflow"
RUN_ID=""
if [[ $DRY_RUN == 1 ]]; then
	echo "[dry-run] wait for Release workflow on tag $VERSION"
else
	for _ in $(seq 1 12); do
		RUN_ID=$(gh run list --workflow Release --branch "$VERSION" --limit 1 --json databaseId -q '.[0].databaseId' || true)
		[[ -n $RUN_ID ]] && break
		sleep 5
	done
	[[ -n $RUN_ID ]] || { echo "could not find Release workflow run for $VERSION" >&2; exit 1; }
	gh run watch "$RUN_ID" --exit-status
fi

if [[ $SKIP_DOCS == 0 && -d $WEB_DIR/.git ]]; then
	say "4. sync and publish cloudex-web docs ($WEB_DIR)"
	DOCS_BRANCH="docs-$VERSION"
	if git -C "$WEB_DIR" rev-parse -q --verify "refs/heads/$DOCS_BRANCH" >/dev/null; then
		echo "merging prepared branch $DOCS_BRANCH into main"
		run git -C "$WEB_DIR" checkout -q main
		run git -C "$WEB_DIR" pull -q --ff-only origin main
		run git -C "$WEB_DIR" merge --no-edit "$DOCS_BRANCH"
	else
		echo "syncing public/node, docsVersion and cli.md on main"
		run git -C "$WEB_DIR" checkout -q main
		run git -C "$WEB_DIR" pull -q --ff-only origin main
		if [[ $DRY_RUN == 0 ]]; then
			cp "$ROOT/scripts/node-install.sh" "$WEB_DIR/public/node"
			node -e '
				const fs = require("fs");
				const p = process.argv[1];
				const v = process.argv[2];
				const s = fs.readFileSync(p, "utf8").replace(/docsVersion:\s*\x27[^\x27]*\x27/, `docsVersion: \x27${v}\x27`);
				fs.writeFileSync(p, s);
			' "$WEB_DIR/src/config.ts" "$VERSION"
			tmpbin=$(mktemp)
			trap 'rm -f "$tmpbin"' EXIT
			(cd "$ROOT/go" && go build -ldflags "-X main.version=$VERSION" -o "$tmpbin" ./cmd/cloudex)
			CLOUDEX_BIN="$tmpbin" node "$WEB_DIR/scripts/cli-reference.mjs"
			(cd "$WEB_DIR" && npm run build)
			if [[ -n $(git -C "$WEB_DIR" status --porcelain) ]]; then
				git -C "$WEB_DIR" add public/node src/config.ts src/content/docs/cli.md
				git -C "$WEB_DIR" commit -m "Docs for $VERSION: sync public/node, docsVersion and cli.md"
			fi
		else
			echo "[dry-run] copy scripts/node-install.sh -> public/node, set docsVersion=$VERSION, regenerate cli.md, build & commit"
		fi
	fi
	run git -C "$WEB_DIR" push origin main
else
	say "4. skipping cloudex-web docs"
fi

if [[ $SKIP_NPM == 0 ]]; then
	say "5. npm stage approval"
	if [[ $SDK_VERSION != "$SEMVER" ]]; then
		echo "packages/sdk version is $SDK_VERSION (not $SEMVER); npm job skipped publishing"
	elif [[ $DRY_RUN == 1 ]]; then
		echo "[dry-run] read staged id for cloudex@$SEMVER from run logs and run npm stage approve"
	else
		STAGE_ID=$(gh run view "$RUN_ID" --log | grep -o "cloudex@$SEMVER (staged with id [0-9a-f-]*" | grep -o '[0-9a-f-]\{36\}' | tail -1 || true)
		echo "$SEMVER staged id: ${STAGE_ID:-not found}"
		if [[ -n $STAGE_ID ]]; then
			npm login || echo "npm login failed; run: npm login && npm stage approve $STAGE_ID"
			npm stage approve "$STAGE_ID" || echo "approve failed; run: npm stage approve $STAGE_ID"
		fi
		curl -s "https://registry.npmjs.org/cloudex?t=$(date +%s)" | python3 -c 'import sys,json; print("npm dist-tags:", json.load(sys.stdin)["dist-tags"])'
	fi
fi

say "done ($VERSION)"

#!/bin/bash
# Fetches what each provider publishes about its protocol into build/published, for the tests that compare it with
# internal/adapters/*/features.txt. It writes only when a version changed, so the tests' cached results last until then.
set -euo pipefail

acp=$1 # the ACP schema's version; the other two are whatever is installed
out=build/published
mkdir -p "$out"
work=$(mktemp -d "$out/.work.XXXXXX")
trap 'rm -rf "$work"' EXIT

fail() {
	echo "$1" >&2
	exit 1
}

# has says whether $1 is there, as version $2.
has() { [ "$(head -n 1 "$out/$1" 2>/dev/null)" = "$2" ]; }

# keep puts file $2 in place as $1, with its version $3 as its first line. It is one file, so that no run which is cut,
# or meets another, leaves one version under the name of another.
keep() {
	{ echo "$3" && cat "$2"; } >"$work/$1"
	mv "$work/$1" "$out/$1"
}

# missing leaves nothing of $1 to compare with.
missing() {
	echo "$2 isn't installed: its feature list isn't checked"
	rm -f "$out/$1"
}

if ! command -v codex >/dev/null; then
	missing codex.json Codex
else
	version=$(codex --version)
	if ! has codex.json "$version"; then
		codex app-server generate-json-schema --experimental --out "$work/codex"
		keep codex.json "$work/codex/codex_app_server_protocol.schemas.json" "$version"
	fi
fi

# Claude Code can't print its protocol. The Agent SDK's types can, and each 2.1.x has its 0.3.x.
if ! command -v claude >/dev/null; then
	missing claude.d.ts "Claude Code"
	rm -f "$out/claude-sdk.mjs"
else
	version=$(claude --version)
	version=${version%% *}
	if ! has claude.d.ts "$version" || ! has claude-sdk.mjs "// $version"; then
		sdk=0.3.${version##*.}
		curl -fsSL --max-time 60 -o "$work/sdk.tgz" \
			"https://registry.npmjs.org/@anthropic-ai/claude-agent-sdk/-/claude-agent-sdk-$sdk.tgz" ||
			fail "can't get the types of Claude Code $version (Agent SDK $sdk)"
		tar -xzf "$work/sdk.tgz" -C "$work" package/sdk.d.ts package/sdk.mjs package/package.json
		grep -qF "\"claudeCodeVersion\": \"$version\"" "$work/package/package.json" ||
			fail "Agent SDK $sdk isn't made for Claude Code $version"
		keep claude.d.ts "$work/package/sdk.d.ts" "$version"
		sed '1{/^#!/d;}' "$work/package/sdk.mjs" >"$work/sdk.mjs" # that can only be the first line
		keep claude-sdk.mjs "$work/sdk.mjs" "// $version"
	fi
fi

if ! has acp.json "$acp"; then
	curl -fsSL --max-time 60 -o "$work/schema.json" \
		"https://github.com/agentclientprotocol/agent-client-protocol/releases/download/schema-v$acp/schema.unstable.json" ||
		fail "can't get ACP's schema $acp"
	keep acp.json "$work/schema.json" "$acp"
fi

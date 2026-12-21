#!/usr/bin/env bash
# Probe both paths with synthetic credentials and an intentionally unusable
# parent home. The fake live test never invokes a provider.
source "$(dirname "$0")/../e2e/enter.sh" || exit 1
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"
mkdir -p scripts/test parent/.agents/tools parent/xdg/opencode-personal
cp -R "$ROOT/scripts/e2e" scripts/
cp "$ROOT/opencode-schema.json" .
echo 'bad config' > parent/.opencode.json
echo 'bad config' > parent/xdg/opencode-personal/.opencode.json
touch parent/.agents/tools/poison.yaml
export HOME="$PWD/parent" XDG_CONFIG_HOME="$PWD/parent/xdg" OPENCODE_PROFILE=personal
export AGENTS_MEMORY_HOME="$HOME/.agents" OPENCODE_SESSION_PROVIDER_TYPE=mysql
export E2E_DB=sqlite OPENCODE_MYSQL_DSN=poison TEST_MYSQL_DSN=poison
export ANTHROPIC_API_KEY=ambient OTHER_SECRET=ambient
export LLM_PROVIDER_API_KEY=fixture-credential LLM_PROVIDER_API_URL=http://127.0.0.1:1

cat > scripts/test/probe.sh <<'PROBE'
#!/usr/bin/env bash
source "$(dirname "$0")/../e2e/enter.sh" || exit 1
set -euo pipefail
[[ "$XDG_CONFIG_HOME" == "$HOME/.config" && ! -e "$HOME/.opencode.json" && ! -e "$HOME/.agents" ]]
[[ -z "${AGENTS_MEMORY_HOME-}${OPENCODE_MYSQL_DSN-}${TEST_MYSQL_DSN-}${ANTHROPIC_API_KEY-}${OTHER_SECRET-}" ]]
echo "$HOME" >> homes
if [[ "$0" == */grep.sh ]]; then
    [[ "$OPENCODE_PROFILE" == e2e && "$LLM_PROVIDER_API_KEY" == fixture-credential ]]
    [[ "$OPENCODE_SESSION_PROVIDER_TYPE" == sqlite ]]
    config="$XDG_CONFIG_HOME/opencode-e2e/.opencode.json"
    read -r provider model < expected
    [[ "$(jq -r '.providers | keys[0]' "$config")" == "$provider" ]]
    [[ "$OPENCODE_TEST_MODEL" == "$model" ]]
    jq -e 'all(.agents[]; .model == "${OPENCODE_TEST_MODEL}")' "$config" >/dev/null
    jq -e '.providers[].apiKey == "${LLM_PROVIDER_API_KEY}" and (.agents.coder.allowTools | index("grep") != null)' "$config" >/dev/null
    if grep -q fixture-credential "$config"; then exit 1; fi
else
    [[ -z "${OPENCODE_PROFILE-}${LLM_PROVIDER_API_KEY-}${LLM_PROVIDER_API_URL-}${OPENCODE_TEST_MODEL-}" ]]
fi
PROBE
cp scripts/test/{probe,grep}.sh
chmod +x scripts/test/*.sh
echo bedrock bedrock.claude-sonnet-5-5 > expected
python3 -I scripts/e2e/run.py /bin/echo
echo anthropic claude-5.5-sonnet > expected
OPENCODE_TEST_MODEL=claude-5.5-sonnet bash scripts/test/grep.sh /bin/echo
[[ "$(sort -u homes | wc -l)" -eq 3 ]]
while IFS= read -r home; do [[ ! -e "$home" ]]; done < homes
if env -u LLM_PROVIDER_API_KEY bash scripts/test/grep.sh /bin/echo > error 2>&1; then
    echo "Missing key did not stop live test" >&2
    exit 1
fi
grep -q LLM_PROVIDER_API_KEY error
echo 'PASS isolated homes, credential selection, model switch, cleanup and missing key'

# Exercise the two-backend runner and failure cleanup even on Docker-free CI.
# The failing fixture must see a fresh DSN, never either of the parent DSNs.
mkdir bin
cat > bin/docker <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
    info) ;;
    run)
        [[ " $* " == *" --publish 127.0.0.1::3306 "* ]]
        while [[ "$1" != --cidfile ]]; do shift; done
        echo fixture-container > "$2"
        ;;
    port) echo 127.0.0.1:49152 ;;
    exec) cat >/dev/null; echo 1 ;;
    rm) [[ "${!#}" == fixture-container ]]; echo removed > cleanup ;;
    *) exit 1 ;;
esac
DOCKER
cat > scripts/test/serve.sh <<'PROBE'
#!/usr/bin/env bash
source "$(dirname "$0")/../e2e/enter.sh" || exit 1
set -euo pipefail
[[ -z "${TEST_MYSQL_DSN-}${LLM_PROVIDER_API_KEY-}" ]]
case "$OPENCODE_SESSION_PROVIDER_TYPE" in
    sqlite) [[ -z "${OPENCODE_MYSQL_DSN-}" ]] ;;
    mysql) [[ "$OPENCODE_MYSQL_DSN" == *'@tcp(127.0.0.1:49152)/e2e'* ]] ;;
    *) exit 1 ;;
esac
echo "$OPENCODE_SESSION_PROVIDER_TYPE" >> backends
if [[ "$OPENCODE_SESSION_PROVIDER_TYPE" == mysql ]]; then exit 42; fi
PROBE
chmod +x bin/docker scripts/test/serve.sh
if PATH="$PWD/bin:$PATH" E2E_DB=both bash scripts/test/serve.sh /bin/echo > error 2>&1; then
    echo 'Failed MySQL script was reported as successful' >&2
    exit 1
fi
[[ "$(cat backends)" == $'sqlite\nmysql' && "$(cat cleanup)" == removed ]]
echo 'PASS SQLite and MySQL selection, private port and cleanup after failure'

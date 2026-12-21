# Direct invocations enter the same runner as Make and the release hook.
# Consume the marker so a nested test also starts with a fresh home.
if [[ -z "${E2E_HOME:-}" || "$E2E_HOME" != "${HOME:-}" || ! -f "$E2E_HOME/.e2e" ]]; then
    exec python3 -I "$(dirname "$0")/../e2e/run.py" --script "$0" "$@"
fi
unset E2E_HOME

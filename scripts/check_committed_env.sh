#!/usr/bin/env bash
# check_committed_env.sh: fail if a committed env profile sets a secret.
#
# server/.env.local and server/.env.ci are committed on purpose and must hold
# no secrets; a local secret belongs in the gitignored *.secret file beside
# them. This catches one added by mistake (it happened once). It looks only at
# variable names, never printing a value.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

status=0
while IFS= read -r f; do
    while IFS= read -r line; do
        name=${line%%=*}
        value=${line#*=}
        if [[ $name =~ (SECRET|PASSWORD|PASSWD|PSK|TOKEN|PRIVATE_KEY) ]] && [[ -n $value ]]; then
            echo "ERROR: $f sets $name: committed profiles hold no secrets; move it to the gitignored $f.secret" >&2
            status=1
        fi
    done < <(grep -E '^[A-Za-z_][A-Za-z0-9_]*=' "$f" || true)
done < <(git ls-files | grep -E '(^|/)\.env[^/]*$' || true)

if [[ $status -eq 0 ]]; then
    echo "committed env profiles: no secrets"
fi
exit $status

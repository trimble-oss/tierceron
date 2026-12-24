#!/bin/bash
set -o pipefail

json_quote() {
    local value="$1" char i
    local LC_ALL=C
    printf '"'
    for ((i = 0; i < ${#value}; i++)); do
        char=${value:i:1}
        case "$char" in
            '"') printf '\\"' ;;
            '\') printf '\\\\' ;;
            [[:cntrl:]]) printf '\\u%04x' "'$char" ;;
            *) printf '%s' "$char" ;;
        esac
    done
    printf '"'
}

write_curator_json() {
    local separator=''
    printf '{'
    while (($#)); do
        printf '%s' "$separator"
        json_quote "$1"
        printf ':'
        json_quote "$2"
        separator=,
        shift 2
    done
    printf '}\n'
}

if [[ -z "${VAULT_ENV}" ]]; then
echo "Enter vault environment being configured: "
read VAULT_ENV
fi

if [[ -z "${AGENT_VAULT_ADDR}" ]]; then
echo "Enter agent vault host base url including port: "
read AGENT_VAULT_ADDR
fi

if [[ ! "${AGENT_VAULT_ADDR}" == "https://"* ]]; then
echo "Agent vault host must begin with https:// "
exit -1
fi

if [[ -z "${SECRET_VAULT_ADDR}" ]]; then
echo "Enter organization vault host base url including port (hit enter if just refreshing org tokens): "
read SECRET_VAULT_ADDR
fi

if [[ ! "${SECRET_VAULT_ADDR}" == "https://"* ]]; then
echo "Organization vault host must begin with https:// "
exit -1
fi

if [[ -z "${VAULT_TOKEN}" ]]; then
echo "Enter agent vault root token: "
read VAULT_TOKEN
fi

if [[ -z "${SECRET_VAULT_MOSO_ROLE}" ]]; then
    read -r -s -p "Enter organization Vault moso role as <roleid>:<secretid>: " SECRET_VAULT_MOSO_ROLE
    echo
fi
if [[ -z "${AGENT_VAULT_SASA_ROLE}" ]]; then
    read -r -s -p "Enter agent Vault sasa role as <roleid>:<secretid>: " AGENT_VAULT_SASA_ROLE
    echo
fi

if [[ -z "${SECRET_VAULT_CONFIG_ROLE}" ]]; then
echo "Enter organization vault bamboo role as <roleid>:<secretid> - "
read SECRET_VAULT_CONFIG_ROLE
fi

if [[ -z "${SECRET_VAULT_PUB_ROLE}" ]]; then
echo "Enter organization vault config pub role as <roleid>:<secretid> - "
read SECRET_VAULT_PUB_ROLE
fi

if [[ -z "${SECRET_VAULT_WICKER_ROLE}" ]]; then
    read -r -s -p "Enter wicker role as <roleid>:<secretid> for curator: " SECRET_VAULT_WICKER_ROLE
    echo
fi
export -n SECRET_VAULT_MOSO_ROLE AGENT_VAULT_SASA_ROLE SECRET_VAULT_WICKER_ROLE
role_uuid='[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}'
if [[ ! "$SECRET_VAULT_MOSO_ROLE" =~ ^${role_uuid}:${role_uuid}$ ]] ||
   [[ ! "$AGENT_VAULT_SASA_ROLE" =~ ^${role_uuid}:${role_uuid}$ ]] ||
   [[ ! "$SECRET_VAULT_WICKER_ROLE" =~ ^${role_uuid}:${role_uuid}$ ]]; then
    echo "Invalid moso, sasa, or wicker role; expected <roleid>:<secretid>." >&2
    exit 1
fi

if [[ -z "${KUBE_PATH}" ]]; then
echo "Enter organization kube config path: "
read KUBE_PATH
fi

export TRC_KUBE_CONFIG=`cat $KUBE_PATH | base64 --wrap=0`

VAULT_API_ADDR=VAULT_ADDR
export VAULT_ADDR
export VAULT_TOKEN
export VAULT_API_ADDR

echo $VAULT_ADDR

if ! write_curator_json \
    vaddress "$AGENT_VAULT_ADDR" caddress "$SECRET_VAULT_ADDR" \
    pubrole "$SECRET_VAULT_PUB_ROLE" configrole "$SECRET_VAULT_CONFIG_ROLE" \
    kubeconfig "$TRC_KUBE_CONFIG" wickerrole "$SECRET_VAULT_WICKER_ROLE" \
    mosorole "$SECRET_VAULT_MOSO_ROLE" sasarole "$AGENT_VAULT_SASA_ROLE" |
    vault write "vaultcurator/$VAULT_ENV" -; then
    echo "Curator update failed; roles were not updated." >&2
    exit 1
fi

unset SECRET_VAULT_MOSO_ROLE AGENT_VAULT_SASA_ROLE SECRET_VAULT_WICKER_ROLE
echo "To load updated credentials, restart curator, the cursors, and their agents in that order."
echo "Replace expired wicker tokens, then restart trcshk after token replacement."

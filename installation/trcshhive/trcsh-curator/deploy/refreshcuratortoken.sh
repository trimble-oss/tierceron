#!/bin/bash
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

if [[ -z "${SECRET_VAULT_PLUGIN_TOKEN}" ]]; then
echo "Enter organization vault plugin token for certification(config_token_ $VAULT_ENV _unrestricted): "
read SECRET_VAULT_PLUGIN_TOKEN
fi

if [[ -z "${VAULT_TOKEN}" ]]; then
echo "Enter agent vault root token: "
read VAULT_TOKEN
fi

if [[ -z "${VAULT_ENV_TOKEN}" ]]; then
echo "Enter agent vault *plugin* environment token with tightly confined write permissions(config_token_pluginany): "
read VAULT_ENV_TOKEN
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
export -n SECRET_VAULT_WICKER_ROLE
wicker_uuid='[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}'
if [[ ! "$SECRET_VAULT_WICKER_ROLE" =~ ^${wicker_uuid}:${wicker_uuid}$ ]]; then
    echo "Invalid wicker role; expected <roleid>:<secretid>." >&2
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

if ! printf '%s' "$SECRET_VAULT_WICKER_ROLE" | vault write vaultcurator/$VAULT_ENV token=$VAULT_ENV_TOKEN vaddress=$AGENT_VAULT_ADDR caddress=$SECRET_VAULT_ADDR ctoken=$SECRET_VAULT_PLUGIN_TOKEN pubrole=$SECRET_VAULT_PUB_ROLE configrole=$SECRET_VAULT_CONFIG_ROLE kubeconfig=$TRC_KUBE_CONFIG wickerrole=-; then
    echo "Curator update failed; wicker role was not updated." >&2
    exit 1
fi

unset SECRET_VAULT_WICKER_ROLE
echo "To load updated wicker credentials, restart curator, cursor-k, and trcshk in that order."
echo "Replace expired wicker tokens, then restart trcshk after token replacement."

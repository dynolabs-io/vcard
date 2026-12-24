#!/usr/bin/env bash
# What bp-vcard renders, and what it refuses. Needs helm and yq (v4).
# CI calls this as: bash render.sh <chart folder>
#
#   D  the defaults, nothing bound: identities and fences only
#   B  bound: the objects, the mounted files, the variables, the sizes
#   R  the routes: what is public, and what never is
#   N  the network: who may call out
#   W  the switches wallet.enabled and linkedin.enabled
#   I  the images, also from a Sovereign's own registry
#   X  what the render refuses
set -euo pipefail
CHART_DIR="$(cd "${1:-$(dirname "$0")/..}" && pwd)"
CAPS="$CHART_DIR/../../../platform/_capabilities"
CI="$CHART_DIR/ci/render-values.yaml"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
FAILED=0

# The chart needs its library; a lock written here is removed again.
if ! ls "$CHART_DIR"/charts/secrets-lib-*.tgz >/dev/null 2>&1; then
  had_lock=0; [ ! -e "$CHART_DIR/Chart.lock" ] || had_lock=1
  helm dependency build "$CHART_DIR" >/dev/null
  [ "$had_lock" = 1 ] || rm -f "$CHART_DIR/Chart.lock"
fi

# check <what it proves> <expected> <found>
check() {
  if [ "$2" = "$3" ]; then echo "PASS $1"; else
    echo "FAIL $1: expected '$2', found '$3'"
    FAILED=1
  fi
}
# render <file> [helm flags]: the bound chart as release "cards".
render() { local out=$1; shift; helm template cards "$CHART_DIR" -f "$CI" "$@" > "$TMP/$out"; }
# query <file> <yq expression>: the matches, on one line
query() { yq ea "[$2] | join(\" \")" "$TMP/$1"; }
# json <file> <yq expression>: the matches as one line of JSON, keys sorted
json() { yq ea -o=json -I=0 "[$2] | sort_keys(..)" "$TMP/$1"; }
# deploy <component>: the yq filter of one Deployment
deploy() { printf 'select(.kind == "Deployment" and .metadata.name == "cards-%s")' "$1"; }
pod() { printf '%s | .spec.template.spec' "$(deploy "$1")"; }
main() { printf '%s | .spec.template.spec.containers[0]' "$(deploy "$1")"; }
# env <file> <component> <variable>
env_of() { query "$1" "$(main "$2") | .env[] | select(.name == \"$3\") | .value"; }
# class <file> <name without its hash>: the name of a SecretProviderClass
class() { query "$1" "select(.kind == \"SecretProviderClass\") | .metadata.name | select(test(\"^$2-[0-9a-f]{8}$\"))"; }
# files <file> <name without its hash>: "<file name>=<path>#<entry>" of each file of a SecretProviderClass
files() { yq ea "select(.kind == \"SecretProviderClass\" and .metadata.name == \"$(class "$1" "$2")\") | .spec.parameters.objects" "$TMP/$1" | yq '[.[] | .objectName + "=" + .secretPath + "#" + .secretKey] | join(" ")'; }
# routes <file> <route>: "<path>><service>" of each match, sorted; several services stand joined with +
routes() { query "$1" "select(.kind == \"HTTPRoute\" and .metadata.name == \"$2\") | .spec.rules[] | (.backendRefs | map(.name) | join(\"+\")) as \$s | .matches[] | .path.type + \":\" + .path.value + \">\" + \$s" | tr ' ' '\n' | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//'; }
# stores <file>: the OpenBao the files of the Pods come from, and the one the Job writes to
stores() {
  yq ea '[select(.kind == "SecretProviderClass") | .spec.parameters.openbaoAddress] | unique | join(",")' "$TMP/$1"
  query "$1" 'select(.kind == "Job") | .spec.template.spec.containers[].env[] | select(.name == "BAO_ADDR") | .value'
}
# refused <what> <message> <helm flags>: the render fails and says why
refused() {
  local what=$1 want=$2; shift 2
  if helm template cards "$CHART_DIR" -f "$CI" "$@" > "$TMP/refused.yaml" 2> "$TMP/refused.txt"; then
    check "X $what is refused" "refused" "rendered"
  else
    check "X $what is refused" "1" "$(grep -c -F -- "$want" "$TMP/refused.txt" || true)"
  fi
}

SERVICES="api linkedin pass photos web"
ALL_ON=(--set wallet.enabled=true --set wallet.passTypeId=pass.org.example.cards --set wallet.teamId=ABCDE12345 --set linkedin.enabled=true)
REGISTRY=(--set global.imageRegistry=registry.example.org)

helm template cards "$CHART_DIR" > "$TMP/default.yaml"
render bound.yaml
render on.yaml "${ALL_ON[@]}"
render mirror.yaml "${ALL_ON[@]}" "${REGISTRY[@]}" --set secrets.generate=true
render epoch.yaml "${ALL_ON[@]}" "${REGISTRY[@]}" --set secrets.generate=true --set generatedSecrets.signing-value.epoch=2
render cilium.yaml --api-versions cilium.io/v2
helm template cards "$CHART_DIR" --set secrets.generate=true > "$TMP/unbound.yaml"
# As an install by hand sets it: no registry, the stage of the platform.
render plain.yaml --set secrets.generate=true --set global.openbaoListenerStage=both-clients-plain

echo "D  defaults"
check "D nothing bound: only the identities and the fences" \
  "NetworkPolicy ServiceAccount" "$(query default.yaml .kind | tr ' ' '\n' | sort -u | tr '\n' ' ' | sed 's/ $//')"
check "D nothing bound: no Job either, also when it is switched on" "$(query default.yaml .kind)" "$(query unbound.yaml .kind)"
check "D no identity gets a token of the Kubernetes API" "false" \
  "$(yq ea '[select(.kind == "ServiceAccount") | .automountServiceAccountToken] | unique | join(" ")' "$TMP/mirror.yaml")"

echo "B  bound"
check "B five Deployments, one per service" \
  "cards-api cards-linkedin cards-pass cards-photos cards-web" \
  "$(query bound.yaml 'select(.kind == "Deployment") | .metadata.name' | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')"
check "B one replica each" "1 1 1 1 1" "$(query bound.yaml 'select(.kind == "Deployment") | .spec.replicas')"
check "B five Services, all ClusterIP on 8080" "ClusterIP:8080 ClusterIP:8080 ClusterIP:8080 ClusterIP:8080 ClusterIP:8080" \
  "$(query bound.yaml 'select(.kind == "Service") | .spec.type + ":" + (.spec.ports[0].port | tostring)')"
check "B no NodePort, no Secret, no copy into a Secret, no secretKeyRef" "0" \
  "$(grep -c -i -E 'nodeport|^kind: Secret$|secretObjects|secretKeyRef|secretRef' "$TMP/on.yaml" || true)"
check "B linkedin-oauth holds its sign-ins in memory: never two at once" "Recreate" \
  "$(query bound.yaml "$(deploy linkedin) | .spec.strategy.type")"
for s in $SERVICES; do
  # A Service without its Pods, or with those of another service, answers nothing or the wrong thing.
  check "B the Service of $s selects the Pods of $s alone" \
    "$(query bound.yaml "$(deploy "$s") | .spec.template.metadata.labels | to_entries | map(select(.key == \"app.kubernetes.io/name\" or .key == \"app.kubernetes.io/instance\" or .key == \"app.kubernetes.io/component\") | .key + \"=\" + .value) | sort | join(\",\")")" \
    "$(query bound.yaml "select(.kind == \"Service\" and .metadata.name == \"cards-$s\") | .spec.selector | to_entries | map(.key + \"=\" + .value) | sort | join(\",\")")"
  check "B $s: probes on the port of the service" "/healthz /readyz /healthz" \
    "$(query bound.yaml "$(main "$s") | (.livenessProbe.httpGet.path, .readinessProbe.httpGet.path, .startupProbe.httpGet.path)")"
  check "B $s: the program listens where its Service and the probes lead" ":8080 http:8080 http http http http" \
    "$(env_of bound.yaml "$s" LISTEN_ADDR) $(query bound.yaml "$(main "$s") | ((.ports[] | .name + \":\" + (.containerPort | tostring)), .livenessProbe.httpGet.port, .readinessProbe.httpGet.port, .startupProbe.httpGet.port)") $(query bound.yaml "select(.kind == \"Service\" and .metadata.name == \"cards-$s\") | .spec.ports[].targetPort")"
  check "B $s: /tmp can be written" "emptyDir" \
    "$(query bound.yaml "$(pod "$s") | (.containers[0].volumeMounts[] | select(.mountPath == \"/tmp\" and .readOnly != true) | .name) as \$n | .volumes[] | select(.name == \$n) | keys | .[] | select(. != \"name\")")"
  check "B $s: numeric user, no privilege, read-only root, no API token" "true:65532:RuntimeDefault:false:true:ALL:false" \
    "$(query on.yaml "$(pod "$s") | (.securityContext.runAsNonRoot | tostring) + \":\" + (.securityContext.runAsUser | tostring) + \":\" + .securityContext.seccompProfile.type + \":\" + (.containers[0].securityContext.allowPrivilegeEscalation | tostring) + \":\" + (.containers[0].securityContext.readOnlyRootFilesystem | tostring) + \":\" + .containers[0].securityContext.capabilities.drop[0] + \":\" + (.automountServiceAccountToken | tostring)")"
  check "B $s: strict start" "1" "$(env_of bound.yaml "$s" VCARD_STRICT)"
  case $s in
    api) want=20m/32Mi/50m/128Mi ;;
    photos) want=20m/32Mi/40m/128Mi ;;
    pass) want=20m/64Mi/150m/256Mi ;;
    *) want=20m/32Mi/30m/128Mi ;;
  esac
  check "B $s: requests and limits" "$want" \
    "$(query bound.yaml "$(main "$s") | .resources | .requests.cpu + \"/\" + .requests.memory + \"/\" + .limits.cpu + \"/\" + .limits.memory")"
done
# millis: the sum of CPU amounts, in m: 500m is 500, a whole core (1) is 1000
millis() { tr ' ' '\n' | awk '{ sum += /m$/ ? $1 + 0 : $1 * 1000 } END { print sum + 0 }'; }
# cpu <kind> <requests or limits>: the sum of all containers of that kind, in m; one that names none fits nowhere
cpu() { query mirror.yaml "select(.kind == \"$1\") | (.spec.template.spec // .spec) | .containers[].resources.$2.cpu // \"9\"" | millis; }
# Plan L, the smallest that holds it (README.md), guarantees 667m and sells 4000m.
# The services wait for the Job, so it has to fit beside them.
for pair in requests:667 limits:4000; do
  what=${pair%%:*}
  free=$((${pair#*:} - $(yq ".instance.resources.$what.cpu" "$CHART_DIR/../../../platform/postgres/chart/values.yaml" | millis) - $(cpu Deployment "$what")))
  check "B plan L holds the CPU $what of the database, the services, and beside them the Job or the function test" "1 1" \
    "$((free >= $(cpu Job "$what"))) $((free >= $(cpu Pod "$what")))"
done
check "B the Go memory target of pass-signer lies below its limit" "200MiB" "$(env_of bound.yaml pass GOMEMLIMIT)"
# The cluster policy refuses these names, whatever the value.
check "B no variable is named like a secret" "0" \
  "$(yq ea '[select(.kind == "Deployment" or (.kind == "Pod")) | (.spec.template.spec // .spec) | .containers[].env[].name] | .[]' "$TMP/on.yaml" | grep -v -x -- '---' | grep -c -i -E 'password|token|key|secret' || true)"

for pair in db:postgres photos:object-storage; do
  alias=${pair%%:*} capability=${pair#*:}
  keys=$(yq '.spec.contracts[] | select(.version == "v1") | .keys[].name' "$CAPS/$capability.yaml")
  want=$(printf '%s\n' "$keys" | sed "s|.*|&=mounted/data/default/shared/binding-$alias/e1#&|" | tr '\n' ' ' | sed 's/ $//')
  check "B $alias: the files are the keys of the contract $capability v1" "$want" "$(files bound.yaml "cards-$alias")"
done
check "B only vcard-api sees the database" "cards-api" \
  "$(query on.yaml 'select(.kind == "Deployment") | select(.spec.template.spec.volumes[].csi.volumeAttributes.secretProviderClass == "'"$(class on.yaml cards-db)"'") | .metadata.name')"
check "B only photo-cdn sees the store" "cards-photos" \
  "$(query on.yaml 'select(.kind == "Deployment") | select(.spec.template.spec.volumes[].csi.volumeAttributes.secretProviderClass == "'"$(class on.yaml cards-photos)"'") | .metadata.name')"
# At an upgrade Helm writes a list after the Deployments, and removes what it no longer renders.
mounted() { query "$1" '[select(.kind == "Deployment") | .spec.template.spec.volumes[].csi.volumeAttributes.secretProviderClass | select(. != null)] | sort | .[]'; }
listed() { query "$1" '[select(.kind == "SecretProviderClass") | .metadata.name] | sort | .[]'; }
check "B every list is mounted, and every mounted list is there" "$(listed on.yaml)" "$(mounted on.yaml)"
render again.yaml
check "B the same values, the same lists" "$(listed bound.yaml)" "$(listed again.yaml)"
check "B one more file: that list gets a new name, the others keep theirs" "cards-api-files cards-linkedin-files cards-pass-files" \
  "$(comm -13 <(listed bound.yaml | tr ' ' '\n') <(listed on.yaml | tr ' ' '\n') | sed 's/-[0-9a-f]*$//' | xargs)"
render moved.yaml --set openbao.addr=https://bao.example.org:1
check "B another OpenBao: no list keeps its name" "" "$(comm -12 <(listed bound.yaml | tr ' ' '\n') <(listed moved.yaml | tr ' ' '\n'))"
check "B Helm keeps the lists of the release before" "keep" \
  "$(yq ea '[select(.kind == "SecretProviderClass") | .metadata.annotations."helm.sh/resource-policy"] | unique | join(",")' "$TMP/on.yaml")"
check "B vcard-api is told where the database files are" "/bindings/db" "$(env_of bound.yaml api DB_BINDING_DIR)"
check "B photo-cdn is told where the store files are" "/bindings/photos" "$(env_of bound.yaml photos STORE_BINDING_DIR)"

SA=mounted/data/default/sa/cards
check "B vcard-api: the signing value and nothing else" "signing-value=$SA/signing-value/e1#password" "$(files bound.yaml cards-api-files)"
check "B linkedin-oauth: the same signing value and nothing else" "signing-value=$SA/signing-value/e1#password" "$(files bound.yaml cards-linkedin-files)"
check "B pass-signer: no file while Wallet is off" "" "$(files bound.yaml cards-pass-files)"
check "B the files come from the OpenBao of the Sovereign, as the role of a workload" "https://openbao.openbao.svc.cluster.local:8202 workload openbao" \
  "$(yq ea '[select(.kind == "SecretProviderClass") | .spec.parameters | .openbaoAddress + " " + .roleName + " " + .audience] | unique | join(",")' "$TMP/on.yaml")"
# The Job writes what the Pods read: the same OpenBao, whoever names it.
BAO=openbao.openbao.svc.cluster.local
check "B the files and the Job: one OpenBao" "https://$BAO:8202 https://$BAO:8202" "$(stores mirror.yaml | xargs)"
check "B the files and the Job follow the stage of the platform" "http://$BAO:8200 http://$BAO:8200" "$(stores plain.yaml | xargs)"
render addr.yaml --set secrets.generate=true --set openbao.addr=https://bao.example.org:1
check "B openbao.addr wins over the stage, for the files and the Job" "https://bao.example.org:1 https://bao.example.org:1" "$(stores addr.yaml | xargs)"
check "B the two values are born for one service account, 43 characters each" \
  "default/sa/cards/signing-value/e1 43 default/sa/cards/wallet-updates/e1 43" \
  "$(yq ea 'select(.kind == "ConfigMap") | .data.plan // ""' "$TMP/mirror.yaml" | grep -E '^default/' | awk '{print $1, $2}' | sort | tr '\n' ' ' | sed 's/ $//')"
check "B a raised epoch: the Job writes the new value, the Pods read it" \
  "default/sa/cards/signing-value/e2 signing-value=$SA/signing-value/e2#password signing-value=$SA/signing-value/e2#password" \
  "$(yq ea 'select(.kind == "ConfigMap") | .data.plan // ""' "$TMP/epoch.yaml" | grep -o -E '^default/[^ ]*/signing-value/[^ ]*') $(files epoch.yaml cards-api-files | cut -d' ' -f1) $(files epoch.yaml cards-linkedin-files | cut -d' ' -f1)"
check "B a raised epoch starts new Pods of the two that read the value, and no others" "cards-api cards-linkedin" \
  "$(for s in $SERVICES; do [ "$(json mirror.yaml "$(deploy "$s") | .spec.template")" = "$(json epoch.yaml "$(deploy "$s") | .spec.template")" ] || echo "cards-$s"; done | xargs)"
check "B the three that read them run as that account, the others do not" \
  "cards-api:cards cards-linkedin:cards cards-pass:cards cards-photos:cards-photos cards-web:cards-web" \
  "$(query bound.yaml 'select(.kind == "Deployment") | .metadata.name + ":" + .spec.template.spec.serviceAccountName' | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')"

IN=default.svc.cluster.local:8080
check "B the addresses inside" "http://cards-photos.$IN http://cards-pass.$IN http://cards-api.$IN http://cards-photos.$IN http://cards-api.$IN http://cards-api.$IN" \
  "$(env_of bound.yaml api PHOTO_CDN_URL) $(env_of bound.yaml api PASS_SIGNER_URL) $(env_of bound.yaml pass VCARD_API_URL) $(env_of bound.yaml pass PHOTO_CDN_URL) $(env_of bound.yaml photos VCARD_API_URL) $(env_of bound.yaml web VCARD_API_URL)"
check "B the public addresses are those of this Application" \
  "https://cdn-cards.acme.example.org https://cards.acme.example.org https://api-cards.acme.example.org https://api-cards.acme.example.org cdn-cards.acme.example.org https://api-cards.acme.example.org/oauth/linkedin/callback" \
  "$(env_of bound.yaml photos PUBLIC_BASE_URL) $(env_of bound.yaml pass WEB_BASE) $(env_of bound.yaml pass VCARD_URL_BASE) $(env_of bound.yaml pass WALLET_WEBSERVICE_URL) $(env_of bound.yaml pass PHOTO_CDN_HOST) $(env_of bound.yaml linkedin LINKEDIN_CALLBACK_URL)"
check "B writes without a session are limited where they arrive" "120 120" \
  "$(env_of bound.yaml api ANON_WRITES_PER_MINUTE) $(env_of bound.yaml photos ANON_WRITES_PER_MINUTE)"
printf 'anonymousWritesPerMinute: 1000000\n' > "$TMP/many-values.yaml"
render many.yaml -f "$TMP/many-values.yaml"
check "B a large limit stays a whole number" "1000000 1000000" \
  "$(env_of many.yaml api ANON_WRITES_PER_MINUTE) $(env_of many.yaml photos ANON_WRITES_PER_MINUTE)"
render none.yaml --set anonymousWritesPerMinute=0
check "B 0 switches the limit off" "0 0" "$(env_of none.yaml api ANON_WRITES_PER_MINUTE) $(env_of none.yaml photos ANON_WRITES_PER_MINUTE)"
check "B vcard-api accepts the sign-in of the app" "io.dynolabs.vcard" "$(env_of bound.yaml api APPLE_BUNDLE_ID)"
check "B the function test counts as a Pod of the release, else the rules keep it away from vcard-api" "bp-vcard cards" \
  "$(query bound.yaml 'select(.kind == "Pod") | .metadata.labels | (."app.kubernetes.io/name", ."app.kubernetes.io/instance")')"
check "B every Pod carries the pull secret" "6" \
  "$(yq ea '[select(.kind == "Deployment" or .kind == "Pod") | (.spec.template.spec // .spec) | select(.imagePullSecrets[0].name == "ghcr-pull")] | length' "$TMP/bound.yaml")"
render two.yaml --set services.api.replicas=2
check "B two replicas of one service: a budget that lets a node drain" "cards-api:1" \
  "$(query two.yaml 'select(.kind == "PodDisruptionBudget") | .metadata.name + ":" + (.spec.minAvailable | tostring)')"
check "B two replicas roll without a gap, one frees its place" "0 1" \
  "$(query two.yaml "$(deploy api) | .spec.strategy.rollingUpdate.maxUnavailable") $(query bound.yaml "$(deploy api) | .spec.strategy.rollingUpdate.maxUnavailable")"

echo "R  routes"
check "R three hosts, one route each" \
  "cards-api:api-cards.acme.example.org cards-page:cards.acme.example.org cards-photos:cdn-cards.acme.example.org" \
  "$(query bound.yaml 'select(.kind == "HTTPRoute") | .metadata.name + ":" + (.spec.hostnames | join(","))' | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')"
check "R every route hangs on the gateway of the Sovereign and leads to a port the Services have" "kube-system/cilium-gateway-console 8080" \
  "$(yq ea '[select(.kind == "HTTPRoute") | .spec.parentRefs[] | .namespace + "/" + .name] | unique | join(",")' "$TMP/bound.yaml") $(yq ea '[select(.kind == "HTTPRoute") | .spec.rules[].backendRefs[].port] | unique | join(",")' "$TMP/bound.yaml")"
check "R the page host serves the start page, the icons and the card pages only" \
  "Exact:/>cards-web Exact:/apple-touch-icon.png>cards-web Exact:/favicon.ico>cards-web Exact:/favicon.svg>cards-web Exact:/logo.png>cards-web PathPrefix:/c>cards-web" \
  "$(routes bound.yaml cards-page)"
check "R the photo host serves photos only" "PathPrefix:/p>cards-photos" "$(routes bound.yaml cards-photos)"
PUBLIC="PathPrefix:/oauth>cards-linkedin PathPrefix:/pass>cards-pass PathPrefix:/v1/auth>cards-api PathPrefix:/v1/blocks>cards-api PathPrefix:/v1/c>cards-api PathPrefix:/v1/cards>cards-api PathPrefix:/v1/crash>cards-api"
REST="PathPrefix:/v1/enrich/linkedin>cards-api PathPrefix:/v1/inbox>cards-api PathPrefix:/v1/leads>cards-api"
check "R the API host: every public prefix by name" \
  "$PUBLIC $REST PathPrefix:/v1/reports>cards-api PathPrefix:/v1/scans>cards-api PathPrefix:/v1/users/me>cards-api PathPrefix:/v>cards-pass" "$(routes bound.yaml cards-api)"
check "R with Wallet: also what an iPhone calls to refresh a pass" \
  "$PUBLIC PathPrefix:/v1/devices>cards-api $REST PathPrefix:/v1/log>cards-api PathPrefix:/v1/passes>cards-api PathPrefix:/v1/reports>cards-api PathPrefix:/v1/scans>cards-api PathPrefix:/v1/users/me>cards-api PathPrefix:/v>cards-pass" \
  "$(routes on.yaml cards-api)"
for f in bound.yaml on.yaml; do
  # A match covers /v1/internal when it is that path, below it, or a prefix above it.
  check "R $f: no match reaches /v1/internal" "0" \
    "$(yq ea '[select(.kind == "HTTPRoute") | .spec.rules[].matches[].path | .type + ":" + .value] | .[]' "$TMP/$f" | grep -c -E '^(PathPrefix:(/|/v1/?)|[A-Za-z]+:/v1/internal.*)$' || true)"
done
check "R no rule has more matches than the older gateway API admits (8)" "true" \
  "$(yq ea '[select(.kind == "HTTPRoute") | .spec.rules[] | .matches | length] | max | . <= 8' "$TMP/on.yaml")"

echo "N  network"
OUT='{"ports":[{"port":443,"protocol":"TCP"}],"to":[{"ipBlock":{"cidr":"0.0.0.0/0","except":["10.0.0.0/8","172.16.0.0/12","192.168.0.0/16","169.254.0.0/16","100.64.0.0/10","127.0.0.0/8"]}}]}'
OWN='{"app.kubernetes.io/instance":"cards","app.kubernetes.io/name":"bp-vcard"}'
DNS='{"ports":[{"port":53,"protocol":"UDP"},{"port":53,"protocol":"TCP"}],"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"kube-system"}},"podSelector":{"matchLabels":{"k8s-app":"kube-dns"}}}]}'
egress() { json "$1" "select(.kind == \"NetworkPolicy\" and .metadata.name == \"$2\") | .spec | {\"who\": .podSelector, \"to\": .egress, \"types\": .policyTypes}"; }
check "N every Pod of the release: names, and the other Pods of the release" \
  '[{"to":['"$DNS"',{"ports":[{"port":8080,"protocol":"TCP"}],"to":[{"podSelector":{"matchLabels":'"$OWN"'}}]}],"types":["Egress"],"who":{"matchLabels":'"$OWN"'}}]' \
  "$(egress bound.yaml cards-inside)"
check "N vcard-api alone: the database" \
  '[{"to":[{"ports":[{"port":5432,"protocol":"TCP"}],"to":[{"podSelector":{}}]}],"types":["Egress"],"who":{"matchLabels":{"app.kubernetes.io/component":"api",'"${OWN#\{}"'}}]' \
  "$(egress bound.yaml cards-database)"
check "N photo-cdn alone: the object store" \
  '[{"to":[{"ports":[{"port":8333,"protocol":"TCP"}],"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"seaweedfs"}}}]}],"types":["Egress"],"who":{"matchLabels":{"app.kubernetes.io/component":"photos",'"${OWN#\{}"'}}]' \
  "$(egress bound.yaml cards-store)"
outside() { printf '[{"to":[%s],"types":["Egress"],"who":{"matchExpressions":[{"key":"app.kubernetes.io/component","operator":"In","values":%s}],"matchLabels":%s}}]' "$OUT" "$1" "$OWN"; }
check "N the outside on 443: vcard-api and pass-signer" "$(outside '["api","pass"]')" "$(egress bound.yaml cards-outside)"
check "N the outside on 443, with LinkedIn: linkedin-oauth too" "$(outside '["api","pass","linkedin"]')" "$(egress on.yaml cards-outside)"
check "N no other policy" "cards-database cards-inside cards-outside cards-store" \
  "$(query on.yaml 'select(.kind == "NetworkPolicy") | .metadata.name' | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')"
check "N without Cilium no policy of its kind" "0" "$(grep -c '^kind: CiliumNetworkPolicy$' "$TMP/bound.yaml" || true)"
check "N with Cilium: no foreign Pod of the namespace reaches vcard-api, and nothing else changes" \
  '[{"enableDefaultDeny":{"egress":false,"ingress":false},"endpointSelector":{"matchLabels":{"app.kubernetes.io/component":"api",'"${OWN#\{}"'},"ingressDeny":[{"fromEndpoints":[{"matchExpressions":[{"key":"app.kubernetes.io/instance","operator":"NotIn","values":["cards"]}]}]}]}]' \
  "$(json cilium.yaml 'select(.kind == "CiliumNetworkPolicy") | .spec')"

echo "W  switches"
check "W off: both features are off" "false false false" \
  "$(env_of bound.yaml api WALLET_ENABLED) $(env_of bound.yaml pass WALLET_ENABLED) $(env_of bound.yaml linkedin LINKEDIN_ENABLED)"
check "W on: both features are on" "true true true" \
  "$(env_of on.yaml api WALLET_ENABLED) $(env_of on.yaml pass WALLET_ENABLED) $(env_of on.yaml linkedin LINKEDIN_ENABLED)"
USER=mounted/data/default/shared/user
check "W off: no Pod waits for a value of a vendor" "0" "$(grep -c "$USER-" "$TMP/bound.yaml" || true)"
check "W on: vcard-api gets the update value" \
  "signing-value=$SA/signing-value/e1#password wallet-updates=$SA/wallet-updates/e1#password" "$(files on.yaml cards-api-files)"
check "W on: pass-signer gets the update value and Apple's files" \
  "wallet-updates=$SA/wallet-updates/e1#password passcert.pem=$USER-vcard-passcert/e1#value passkey.pem=$USER-vcard-passkey/e1#value wwdr.pem=$USER-vcard-wwdr/e1#value" \
  "$(files on.yaml cards-pass-files)"
check "W on: linkedin-oauth gets LinkedIn's two values" \
  "signing-value=$SA/signing-value/e1#password linkedin-id=$USER-vcard-linkedin-id/e1#value linkedin-value=$USER-vcard-linkedin-value/e1#value" \
  "$(files on.yaml cards-linkedin-files)"
for s in api pass linkedin; do
  check "W on: $s mounts its files where it looks for them" "/etc/vcard/files /etc/vcard/files" \
    "$(env_of on.yaml "$s" VCARD_FILES_DIR) $(query on.yaml "$(main "$s") | .volumeMounts[] | select(.name == \"files\") | .mountPath")"
done
check "W on: the pass carries the identifiers of the form" "pass.org.example.cards ABCDE12345" \
  "$(env_of on.yaml pass APPLE_PASS_TYPE_ID) $(env_of on.yaml pass APPLE_TEAM_ID)"

check "W the Job that makes the random values runs only when it is asked for" "0 1" \
  "$(grep -c '^kind: Job$' "$TMP/on.yaml" || true) $(grep -c '^kind: Job$' "$TMP/mirror.yaml" || true)"

echo "I  images"
VERSION=$(yq .appVersion "$CHART_DIR/Chart.yaml")
images() { yq ea '[select(.kind == "Deployment" or .kind == "Pod" or .kind == "Job") | (.spec.template.spec // .spec) | .containers[].image] | unique | sort | join(" ")' "$TMP/$1"; }
LIST="ghcr.io/openova-io/openova/vcard-api:$VERSION ghcr.io/openova-io/openova/vcard-linkedin-oauth:$VERSION ghcr.io/openova-io/openova/vcard-pass-signer:$VERSION ghcr.io/openova-io/openova/vcard-photo-cdn:$VERSION ghcr.io/openova-io/openova/vcard-web-profile:$VERSION"
CURL=curlimages/curl:8.10.1
check "I the images at appVersion" "$LIST" "$(images on.yaml)"
check "I own registry: every image comes from it, the birth Job's too" \
  "${LIST//ghcr.io/registry.example.org} registry.example.org/proxy-dockerhub/$CURL" "$(images mirror.yaml)"
check "I no registry: the Job runs the image its library names, behind the proxy of the platform" \
  "$LIST library/proxy-dockerhub/$CURL" "$(images plain.yaml | sed -E 's|[^ /]+(/proxy-dockerhub/)|library\1|')"
DIGEST=sha256:$(printf '%064d' 7)
FOREIGN=() want=""
for pair in api:vcard-api linkedin:linkedin-oauth pass:pass-signer photos:photo-cdn web:web-profile; do
  name=${pair%%:*} image=ghcr.io/dynolabs-io/vcard/api/${pair#*:}
  FOREIGN+=(--set "images.$name.repository=$image" --set-string "images.$name.tag=0a1b2c3" --set "images.$name.digest=$DIGEST")
  want="$want $image:0a1b2c3@$DIGEST"
done
want=$(tr ' ' '\n' <<< "${want# }" | sort | tr '\n' ' ' | sed 's/ $//')
render foreign.yaml "${FOREIGN[@]}"
render foreign-mirror.yaml "${FOREIGN[@]}" "${REGISTRY[@]}"
check "I images of another place stay as they are given" "$want" "$(images foreign.yaml)"
check "I own registry: images of another place still stay" "$want" "$(images foreign-mirror.yaml)"
render digest.yaml "${REGISTRY[@]}" --set images.api.digest="$DIGEST"
check "I own registry: the digest a build writes goes along" "registry.example.org/openova-io/openova/vcard-api@$DIGEST" \
  "$(query digest.yaml "$(main api) | .image")"
# The default render shows no image, so the release reads them from the annotation.
check "I the annotation names every image of the chart" "docker.io/$CURL $LIST" \
  "$(yq '.annotations."artifacthub.io/images"' "$CHART_DIR/Chart.yaml" | yq '[.[].image] | sort | join(" ")')"

echo "X  refusals"
refused "a wrong contract" 'bindings.db is postgres/v2, want postgres/v1' --set bindings.db.contract=v2
refused "a missing binding" 'bindings.photos is missing' --set bindings.photos=null
refused "a binding without a path" 'bindings.db.path is empty' --set bindings.db.path=
refused "a release without its host names" 'no host name for the endpoint' --set openova.endpoints=null
refused "Wallet without the pass type" 'wallet.passTypeId is empty' --set wallet.enabled=true --set wallet.teamId=ABCDE12345
refused "Wallet without the team" 'wallet.teamId is empty' --set wallet.enabled=true --set wallet.passTypeId=pass.org.example.cards
refused "a digest that is none" 'images.web.digest must be sha256:<64 hex digits>' --set images.web.digest=sha256:12
refused "a tag of digits without quotes" 'images.api.tag must stand in quotes' --set images.api.tag=1234567
for limit in '"120/min"' '"1e3"' '""' null -1 1.5; do
  refused "a limit of writes that is $limit" 'anonymousWritesPerMinute must be a whole number of 0 or more' --set-json "anonymousWritesPerMinute=$limit"
done
refused "a service account set by hand" 'set by the chart' --set generatedSecrets.signing-value.serviceAccount=other
check "X the hosts of route.hosts win" "a.example.org b.example.org c.example.org" \
  "$(render hosts.yaml --set openova.endpoints=null --set route.hosts.page=b.example.org --set route.hosts.api=a.example.org --set route.hosts.photos=c.example.org; query hosts.yaml 'select(.kind == "HTTPRoute") | .spec.hostnames[]' | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')"

[ "$FAILED" = 0 ] && echo "render.sh: every check passed" || echo "render.sh: FAILED"
exit "$FAILED"

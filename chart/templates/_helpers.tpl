{{/* The labels that select the Pods of one service. Input: root, component. */}}
{{- define "vcard.selector" -}}
app.kubernetes.io/name: bp-vcard
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end }}

{{/* The labels of every object. Input: root, component (optional). */}}
{{- define "vcard.labels" -}}
app.kubernetes.io/name: bp-vcard
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/version: {{ .root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .root.Release.Service }}
catalyst.openova.io/blueprint: bp-vcard
{{- with .component }}
app.kubernetes.io/component: {{ . }}
{{- end }}
{{- end }}

{{/* One image reference, for every image of the chart: the repository, its tag
     (appVersion when neither tag nor digest is given) and its digest.
     global.imageRegistry, the registry of the Sovereign, takes the place of the
     host for two kinds of image: the platform's own, under the same path, and
     those of docker.io, behind proxy-dockerhub. An image of any other place stays
     as it was given. A tag that YAML read as a number would come out changed, so
     it stops the render. Input: root, name (a key of `images`). */}}
{{- define "vcard.image" -}}
{{- $image := index .root.Values.images .name }}
{{- if not (has (kindOf $image.tag) (list "string" "invalid")) }}{{ fail (printf "images.%s.tag must stand in quotes, without them it is read as a number" .name) }}{{ end }}
{{- $repository := $image.repository }}
{{- with .root.Values.global.imageRegistry }}
{{- $registry := trimSuffix "/" . }}
{{- if hasPrefix "ghcr.io/openova-io/" $repository }}
{{- $repository = printf "%s/%s" $registry (trimPrefix "ghcr.io/" $repository) }}
{{- else if hasPrefix "docker.io/" $repository }}
{{- $repository = printf "%s/proxy-dockerhub/%s" $registry (trimPrefix "docker.io/" $repository) }}
{{- end }}
{{- end }}
{{- $repository }}
{{- if or $image.tag (not $image.digest) }}:{{ $image.tag | default .root.Chart.AppVersion }}{{ end }}
{{- with $image.digest }}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" .) }}{{ fail (printf "images.%s.digest must be sha256:<64 hex digits>, not %q" $.name .) }}{{ end }}
{{- printf "@%s" . }}
{{- end }}
{{- end }}

{{/* The limit of writes without a session. Helm reads a number of a values file
     as a float; toJson writes it out whole. Text would become 0, which is no
     limit, so everything but a whole number stops the render. */}}
{{- define "vcard.anonymousWrites" -}}
{{- $limit := toJson .Values.anonymousWritesPerMinute }}
{{- if not (regexMatch "^[0-9]+$" $limit) }}{{ fail (printf "anonymousWritesPerMinute must be a whole number of 0 or more, without quotes (0 is no limit), not %s" $limit) }}{{ end }}
{{- $limit }}
{{- end }}

{{/* The files of each contract this chart mounts: alias -> contract, keys. */}}
{{- define "vcard.contracts" -}}
{{- dict
  "db" (dict "id" "postgres/v1" "keys" (list "type" "provider" "host" "port" "database" "username" "password" "sslmode" "ca.crt"))
  "photos" (dict "id" "object-storage/v1" "keys" (list "type" "provider" "endpoint" "region" "bucket" "path-style" "access-key-id" "secret-access-key" "ca.crt"))
  | toJson }}
{{- end }}

{{/* The bindings as a JSON object: alias -> {path, mountPath, keys}. Empty when
     nothing is bound; a half-written binding stops the render. */}}
{{- define "vcard.bindings" -}}
{{- $contracts := include "vcard.contracts" . | fromJson }}
{{- $bindings := .Values.bindings | default dict }}
{{- $out := dict }}
{{- if $bindings }}
{{- range $alias := keys $contracts | sortAlpha }}
{{- $contract := get $contracts $alias }}
{{- $binding := get $bindings $alias }}
{{- if not (kindIs "map" $binding) }}{{ fail (printf "bindings.%s is missing" $alias) }}{{ end }}
{{- $id := printf "%s/%s" (toString $binding.capability) (toString $binding.contract) }}
{{- if ne $id $contract.id }}{{ fail (printf "bindings.%s is %s, want %s" $alias $id $contract.id) }}{{ end }}
{{- $_ := set $out $alias (dict "path" (required (printf "bindings.%s.path is empty" $alias) $binding.path) "mountPath" (required (printf "bindings.%s.mountPath is empty" $alias) $binding.mountPath) "keys" $contract.keys) }}
{{- end }}
{{- end }}
{{- toJson $out }}
{{- end }}

{{/* "true" when the release is bound, else empty: the condition of everything
     but the identities and the fences. */}}
{{- define "vcard.bound" -}}
{{- if include "vcard.bindings" . | fromJson }}true{{ end }}
{{- end }}

{{/* The public host name of one endpoint of the card: route.hosts, else what
     the platform wrote. A service without it would hand out addresses of
     another installation (the defaults in its code), so its absence stops the
     render. Input: root, endpoint. */}}
{{- define "vcard.host" -}}
{{- $name := .endpoint }}
{{- $host := index .root.Values.route.hosts $name }}
{{- range (dig "openova" "endpoints" list (.root.Values | toJson | fromJson)) | default list }}
{{- if and (not $host) (eq (toString .name) $name) }}{{ $host = .hostname }}{{ end }}
{{- end }}
{{- $host | required (printf "no host name for the endpoint %s: openova.endpoints does not have it and route.hosts.%s is empty" $name $name) }}
{{- end }}

{{/* The address of one service inside the cluster. Input: root, component. */}}
{{- define "vcard.url" -}}
http://{{ .root.Release.Name }}-{{ .component }}.{{ .root.Release.Namespace }}.svc.cluster.local:8080
{{- end }}

{{/* The fixed files one service reads from /etc/vcard/files, as a JSON list of
     {file, path, entry}. A vendor's value is in the list only while its switch
     is on: a Pod waits for a file that does not exist. The two random values lie
     below the service account that vcard-api, linkedin-oauth and pass-signer
     share. Input: root, component. */}}
{{- define "vcard.files" -}}
{{- $root := .root }}
{{- $values := $root.Values }}
{{- $born := list }}
{{- $vendor := dict }}
{{- if eq .component "api" }}
{{- $born = append $born "signing-value" }}
{{- if $values.wallet.enabled }}{{ $born = append $born "wallet-updates" }}{{ end }}
{{- else if eq .component "linkedin" }}
{{- $born = append $born "signing-value" }}
{{- if $values.linkedin.enabled }}{{ $vendor = $values.vendorFiles.linkedin }}{{ end }}
{{- else if and (eq .component "pass") $values.wallet.enabled }}
{{- $born = append $born "wallet-updates" }}
{{- $vendor = $values.vendorFiles.wallet }}
{{- end }}
{{- $out := list }}
{{- range $born }}
{{- $epoch := int (index $values.generatedSecrets .).epoch }}
{{- $out = append $out (dict "file" . "path" (printf "mounted/data/%s/sa/%s/%s/e%d" $root.Release.Namespace $root.Release.Name . $epoch) "entry" "password") }}
{{- end }}
{{- range $file := keys $vendor | sortAlpha }}
{{- $out = append $out (dict "file" $file "path" (printf "mounted/data/%s/shared/user-%s/e1" $root.Release.Namespace (get $vendor $file)) "entry" "value") }}
{{- end }}
{{- toJson $out }}
{{- end }}

{{/* Which entries of OpenBao become which files: the SecretProviderClasses, as
     {alias: {name, spec}}. One per binding (db, photos: every file of the
     contract), and one per service that reads fixed files (<component>-files),
     so that no Pod sees a file it does not use.
     The name holds a hash of the spec. At an upgrade Helm writes a class after
     the Deployments: under a fixed name a new Pod could mount the old list. A
     new list so starts new Pods by itself, and they wait until it is there. */}}
{{- define "vcard.classes" -}}
{{- $lists := dict }}
{{- range $alias, $binding := include "vcard.bindings" . | fromJson }}
{{- $list := list }}
{{- range $binding.keys }}{{ $list = append $list (dict "file" . "path" $binding.path "entry" .) }}{{ end }}
{{- $_ := set $lists $alias $list }}
{{- end }}
{{- range $component := list "api" "linkedin" "pass" }}
{{- with include "vcard.files" (dict "root" $ "component" $component) | fromJsonArray }}{{ $_ := set $lists (printf "%s-files" $component) . }}{{ end }}
{{- end }}
{{- $address := .Values.openbao.addr | default (include "openova.openbao.address" .) }}
{{- $out := dict }}
{{- range $alias, $list := $lists }}
{{- $objects := list }}
{{- range $list }}{{ $objects = append $objects (dict "objectName" .file "secretPath" .path "secretKey" .entry) }}{{ end }}
{{- $spec := dict "provider" "openbao" "parameters" (dict "openbaoAddress" $address "roleName" $.Values.openbao.role "audience" "openbao" "objects" (toYaml $objects)) }}
{{- $_ := set $out $alias (dict "name" (printf "%s-%s-%s" $.Release.Name $alias (toJson $spec | sha256sum | trunc 8)) "spec" $spec) }}
{{- end }}
{{- toJson $out }}
{{- end }}

{{/* The security context of a Pod and of a container. */}}
{{- define "vcard.podSecurity" -}}
runAsNonRoot: true
runAsUser: 65532
runAsGroup: 65532
fsGroup: 65532
seccompProfile: {type: RuntimeDefault}
{{- end }}
{{- define "vcard.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: {drop: [ALL]}
{{- end }}

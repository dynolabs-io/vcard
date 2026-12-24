{{/* The Deployment and the Service of one of the five services, and its
     disruption budget once it has more than one replica. What differs between
     them stands in the file of each service.

     Input:
       root            the chart
       component       api, photos, pass, linkedin or web: the name in the
                       cluster is <release>-<component>
       program         the name of the program, for the container
       serviceAccount  the identity that reads its files
       binding         the alias of the binding it mounts, if any
       bindingVariable the variable that names the folder of that binding
       env             its variables
       single          true: never two Pods at once */}}
{{- define "vcard.workload" -}}
{{- $root := .root }}
{{- $name := printf "%s-%s" $root.Release.Name .component }}
{{- $sizes := index $root.Values.services .component }}
{{- $replicas := 1 }}
{{- if not .single }}{{ $replicas = int $sizes.replicas }}{{ end }}
{{- $selector := include "vcard.selector" (dict "root" $root "component" .component) }}
{{- $labels := include "vcard.labels" (dict "root" $root "component" .component) }}
{{- $files := include "vcard.files" (dict "root" $root "component" .component) | fromJsonArray }}
{{- $env := merge (dict "LISTEN_ADDR" ":8080" "VCARD_STRICT" "1") .env }}
{{- if $files }}{{ $_ := set $env "VCARD_FILES_DIR" "/etc/vcard/files" }}{{ end }}
{{- $bound := dict }}
{{- with .binding }}{{ $bound = get (include "vcard.bindings" $root | fromJson) . }}{{ end }}
{{- $folder := get $bound "mountPath" }}
{{- if $folder }}{{ $_ := set $env .bindingVariable $folder }}{{ end }}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ $name }}
  namespace: {{ $root.Release.Namespace }}
  labels: {{- $labels | nindent 4 }}
spec:
  replicas: {{ $replicas }}
  {{- if .single }}
  strategy: {type: Recreate}
  {{- else }}
  strategy:
    type: RollingUpdate
    # A single Pod may leave before the new one is ready: on a full node the
    # new one would otherwise wait for a place for ever.
    rollingUpdate: {maxUnavailable: {{ ternary 0 1 (gt $replicas 1) }}, maxSurge: 1}
  {{- end }}
  selector:
    matchLabels: {{- $selector | nindent 6 }}
  template:
    metadata:
      labels: {{- $labels | nindent 8 }}
      annotations:
        # A running Pod keeps the folders it was started with: another path (a
        # raised epoch, a new binding) starts new Pods.
        checksum/mounted-files: {{ printf "%s %s" (toJson $files) (get $bound "path") | sha256sum }}
    spec:
      serviceAccountName: {{ .serviceAccount }}
      automountServiceAccountToken: false
      {{- with $root.Values.imagePullSecrets }}
      imagePullSecrets: {{- toYaml . | nindent 8 }}
      {{- end }}
      securityContext: {{- include "vcard.podSecurity" $root | nindent 8 }}
      {{- if gt $replicas 1 }}
      topologySpreadConstraints:
        - maxSkew: 1
          topologyKey: kubernetes.io/hostname
          whenUnsatisfiable: ScheduleAnyway
          labelSelector:
            matchLabels: {{- $selector | nindent 14 }}
      {{- end }}
      containers:
        - name: {{ .program }}
          image: {{ include "vcard.image" (dict "root" $root "name" .component) | quote }}
          imagePullPolicy: {{ $root.Values.images.pullPolicy }}
          env:
            {{- range $variable := keys $env | sortAlpha }}
            - {name: {{ $variable }}, value: {{ get $env $variable | toString | quote }}}
            {{- end }}
          ports:
            - {name: http, containerPort: 8080}
          startupProbe:
            httpGet: {path: /healthz, port: http}
            periodSeconds: 5
            failureThreshold: 60
          livenessProbe:
            httpGet: {path: /healthz, port: http}
            timeoutSeconds: 3
          readinessProbe:
            httpGet: {path: /readyz, port: http}
            timeoutSeconds: 5
          resources: {{- toYaml $sizes.resources | nindent 12 }}
          securityContext: {{- include "vcard.containerSecurity" $root | nindent 12 }}
          volumeMounts:
            {{- if $folder }}
            - {name: binding, mountPath: {{ $folder }}, readOnly: true}
            {{- end }}
            {{- if $files }}
            - {name: files, mountPath: /etc/vcard/files, readOnly: true}
            {{- end }}
            - {name: tmp, mountPath: /tmp}
      volumes:
        {{- if $folder }}
        - name: binding
          csi:
            driver: secrets-store.csi.k8s.io
            readOnly: true
            volumeAttributes: {secretProviderClass: {{ $root.Release.Name }}-{{ .binding }}}
        {{- end }}
        {{- if $files }}
        - name: files
          csi:
            driver: secrets-store.csi.k8s.io
            readOnly: true
            volumeAttributes: {secretProviderClass: {{ $name }}-files}
        {{- end }}
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: {{ $name }}
  namespace: {{ $root.Release.Namespace }}
  labels: {{- $labels | nindent 4 }}
spec:
  type: ClusterIP
  selector: {{- $selector | nindent 4 }}
  ports:
    - {name: http, port: 8080, targetPort: http}
{{- if gt $replicas 1 }}
---
# A node that is drained takes one Pod at a time.
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: {{ $name }}
  namespace: {{ $root.Release.Namespace }}
  labels: {{- $labels | nindent 4 }}
spec:
  minAvailable: 1
  selector:
    matchLabels: {{- $selector | nindent 6 }}
{{- end }}
{{- end }}

{{- define "kur8io-workloads.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kur8io-workloads.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Labels and the selector of a component: (list . "controller").
*/}}
{{- define "kur8io-workloads.selectorLabels" -}}
{{- $root := index . 0 -}}
app.kubernetes.io/name: {{ include "kur8io-workloads.name" $root }}
app.kubernetes.io/instance: {{ $root.Release.Name }}
app.kubernetes.io/component: {{ index . 1 }}
{{- end }}

{{- define "kur8io-workloads.labels" -}}
{{- $root := index . 0 -}}
helm.sh/chart: {{ printf "%s-%s" $root.Chart.Name $root.Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
app.kubernetes.io/part-of: kuratio
{{ include "kur8io-workloads.selectorLabels" . }}
app.kubernetes.io/version: {{ $root.Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ $root.Release.Service }}
{{- end }}

{{- define "kur8io-workloads.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "kur8io-workloads.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Where people open the UI: the host of the Route, or else the first one of the
Ingress.
*/}}
{{- define "kur8io-workloads.uiURL" -}}
{{- $ui := .Values.ui }}
{{- $host := "" }}
{{- if $ui.route.enabled }}
{{- $host = required "ui.route.host is required: the host name that people open" $ui.route.host }}
{{- else if $ui.ingress.enabled }}
{{- if not $ui.ingress.hosts }}
{{- fail "ui.ingress.hosts is required: the host names that people open" }}
{{- end }}
{{- $host = (first $ui.ingress.hosts).host }}
{{- else }}
{{- $host = trimSuffix "/auth/callback" ($ui.auth.oidc.redirectURL | default "") | trimPrefix "https://" }}
{{- if not $host }}
{{- fail "enable ui.route or ui.ingress, or set ui.auth.oidc.redirectURL: the login needs to know where people open the UI" }}
{{- end }}
{{- end }}
{{- printf "https://%s" $host }}
{{- end }}

{{- define "kur8io.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kur8io.fullname" -}}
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

{{- define "kur8io.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kur8io.labels" -}}
helm.sh/chart: {{ include "kur8io.chart" . }}
{{ include "kur8io.selectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "kur8io.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kur8io.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: controller
{{- end }}

{{- define "kur8io.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "kur8io.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{- define "kur8io.agentSelectorLabels" -}}
app.kubernetes.io/name: {{ include "kur8io.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: agent
{{- end }}

{{- define "kur8io.agentLabels" -}}
helm.sh/chart: {{ include "kur8io.chart" . }}
{{ include "kur8io.agentSelectorLabels" . }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
API server endpoints for --api-endpoints: the endpoints, then the extra ones.
*/}}
{{- define "kur8io.apiEndpoints" -}}
{{- concat (.Values.apiServer.endpoints | default list) (.Values.apiServer.extraEndpoints | default list) | join "," -}}
{{- end }}

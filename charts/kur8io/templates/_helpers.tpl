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

{{/*
Kuratio's rules about itself (rules/kuratio) find its pods by this label. It
is in no selector: those cannot change on an upgrade.
*/}}
{{- define "kur8io.partOf" -}}
app.kubernetes.io/part-of: kuratio
{{- end }}

{{- define "kur8io.labels" -}}
helm.sh/chart: {{ include "kur8io.chart" . }}
{{ include "kur8io.partOf" . }}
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
{{ include "kur8io.partOf" . }}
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

{{/*
"true" when the controller runs on the host network. Only an explicit false
turns it off: values kept from an older chart (helm upgrade --reuse-values)
do not have the key.
*/}}
{{- define "kur8io.managerHostNetwork" -}}
{{- if ne (toString .Values.manager.hostNetwork) "false" }}true{{ end }}
{{- end }}

{{/*
The controller's API server endpoints. On the pod network the node's own
addresses are left out: there 127.0.0.1 is the pod. With no endpoint left it
uses the kubernetes Service.
*/}}
{{- define "kur8io.managerApiEndpoints" -}}
{{- if include "kur8io.managerHostNetwork" . }}
{{- include "kur8io.apiEndpoints" . }}
{{- else }}
{{- $eps := list }}
{{- range concat (.Values.apiServer.endpoints | default list) (.Values.apiServer.extraEndpoints | default list) }}
{{- if not (regexMatch "^(local$|localhost:|127\\.|\\[::1\\]:)" .) }}
{{- $eps = append $eps . }}
{{- end }}
{{- end }}
{{- join "," $eps }}
{{- end }}
{{- end }}

{{/*
"true" with fencing. Values kept from an older chart (helm upgrade
--reuse-values) do not have the key.
*/}}
{{- define "kur8io.fencing" -}}
{{- if and .Values.agent.enabled (dig "fencing" "enabled" false .Values.agent) }}true{{ end }}
{{- end }}

{{/*
Combinations that would look installed but not work, or not be safe.
*/}}
{{- define "kur8io.validate" -}}
{{- $pack := .Values.policyPack | default "none" }}
{{- if and (not (include "kur8io.managerHostNetwork" .)) (has $pack (list "suggest" "node-recovery" "unsafe")) }}
{{- fail (printf "policyPack %s needs manager.hostNetwork: on the pod network the controller depends on what it would repair" $pack) }}
{{- end }}
{{- if include "kur8io.fencing" . }}
{{- if not .Values.agent.watchdog.enabled }}
{{- fail "agent.fencing needs agent.watchdog.enabled: the watchdog is what resets the node" }}
{{- end }}
{{- if not .Values.agent.nodeNetworkPort }}
{{- fail "agent.fencing needs agent.nodeNetworkPort: the agents ask each other whether they have lost the API" }}
{{- end }}
{{- if not .Values.agent.ownNodeOnly }}
{{- fail "agent.fencing needs agent.ownNodeOnly: an agent that could write another node's Lease could free the volumes of a node that runs" }}
{{- end }}
{{- end }}
{{- if not .Values.agent.enabled }}
{{- if eq $pack "node-recovery" }}
{{- fail "policyPack node-recovery needs agent.enabled: the node agent runs its repairs" }}
{{- end }}
{{- range $name := list "flannel" "cilium" "ovn" }}
{{- if dig $name "enabled" false ($.Values.plugins | default dict) }}
{{- fail (printf "plugins.%s needs agent.enabled: only the node agent calls it" $name) }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}

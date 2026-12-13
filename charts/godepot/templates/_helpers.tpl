{{- define "godepot.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "godepot.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}{{- .Release.Name | trunc 63 | trimSuffix "-" -}}{{- else -}}{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}{{- end -}}
{{- end -}}
{{- end -}}

{{- define "godepot.labels" -}}
app.kubernetes.io/name: {{ include "godepot.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end -}}

{{- define "godepot.selector" -}}
app.kubernetes.io/name: {{ include "godepot.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "godepot.image" -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end -}}

{{/* the Secret that holds the secret of the tenant and the seal key */}}
{{- define "godepot.secret" -}}
{{- default (include "godepot.fullname" .) .Values.existingSecret -}}
{{- end -}}

{{/* an environment variable that is set only when its value is not the program's default (0 or "") */}}
{{- define "godepot.optEnv" -}}
{{- if .value }}
- {name: {{ .name }}, value: {{ .value | toString | quote }}}
{{- end }}
{{- end -}}

{{- define "portico.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}{{ .Release.Name | trunc 63 | trimSuffix "-" }}{{- else -}}{{ printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" }}{{- end -}}
{{- end -}}

{{- define "portico.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "portico.selector" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "portico.secretName" -}}
{{- if .Values.existingSecret -}}{{ .Values.existingSecret }}{{- else -}}{{ include "portico.fullname" . }}{{- end -}}
{{- end -}}

{{- define "portico.pvcName" -}}
{{- if .Values.persistence.existingClaim -}}{{ .Values.persistence.existingClaim }}{{- else -}}{{ include "portico.fullname" . }}{{- end -}}
{{- end -}}

{{- define "portico.isPostgres" -}}
{{- if eq (toString .Values.database.type) "postgresql" -}}true{{- end -}}
{{- end -}}

{{/* 90% of the memory limit in bytes. Empty without a limit in Mi, Gi, M or G. */}}
{{- define "portico.goMemoryLimit" -}}
{{- $limits := (.Values.resources | default dict).limits | default dict -}}
{{- $memory := toString $limits.memory -}}
{{- if regexMatch "^[0-9]+([.][0-9]+)?(Mi|Gi|M|G)$" $memory -}}
{{- $unit := get (dict "Mi" 1048576 "Gi" 1073741824 "M" 1000000 "G" 1000000000) (regexFind "[A-Za-z]+$" $memory) -}}
{{- mulf (regexFind "^[0-9.]+" $memory) $unit 0.9 | int64 -}}
{{- end -}}
{{- end -}}

{{- define "portico.renderedConfig" -}}
{{- $cfg := .Values.config -}}
{{- if not .Values.oidc.enabled -}}
{{- $cfg = replace "public_url: !env PORTICO_PUBLIC_URL" "public_url: \"${PORTICO_PUBLIC_URL:-http://localhost:8080}\"" $cfg -}}
{{- $cfg = replace "issuer: !env PORTICO_OIDC_ISSUER" "issuer: !env-optional PORTICO_OIDC_ISSUER" $cfg -}}
{{- $cfg = replace "client_id: !env PORTICO_OIDC_CLIENT_ID" "client_id: !env-optional PORTICO_OIDC_CLIENT_ID" $cfg -}}
{{- $cfg = replace "client_secret: !env PORTICO_OIDC_CLIENT_SECRET" "client_secret: !env-optional PORTICO_OIDC_CLIENT_SECRET" $cfg -}}
{{- $cfg = replace "session_secret: !env PORTICO_SESSION_SECRET" "session_secret: !env-optional PORTICO_SESSION_SECRET" $cfg -}}
{{- end -}}
{{- $cfg -}}
{{- end -}}

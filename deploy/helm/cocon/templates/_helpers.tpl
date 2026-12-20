{{- define "cocon.name" -}}
{{- .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "cocon.fullname" -}}
{{- if contains .Chart.Name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name .Chart.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "cocon.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: {{ include "cocon.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/* Selector labels; call with (dict "root" $ "component" "api"). */}}
{{- define "cocon.selectorLabels" -}}
app.kubernetes.io/name: {{ include "cocon.name" .root }}
app.kubernetes.io/instance: {{ .root.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{- define "cocon.image" -}}
{{- if .Values.image.digest -}}
{{ .Values.image.repository }}@{{ .Values.image.digest }}
{{- else -}}
{{ .Values.image.repository }}:{{ .Values.image.tag | default .Chart.AppVersion }}
{{- end -}}
{{- end -}}

{{- define "cocon.secretName" -}}
{{- .Values.secrets.existingSecret | default (printf "%s-secrets" (include "cocon.fullname" .)) -}}
{{- end -}}

{{- define "cocon.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- .Values.serviceAccount.name | default (include "cocon.fullname" .) -}}
{{- else -}}
{{- .Values.serviceAccount.name | default "default" -}}
{{- end -}}
{{- end -}}

{{/* Fails rendering with a clear message when required values are missing. */}}
{{- define "cocon.validate" -}}
{{- if not .Values.publicURL -}}
{{- fail "publicURL is required (e.g. --set publicURL=https://cocon.example.com)" -}}
{{- end -}}
{{- if not .Values.secrets.existingSecret -}}
{{- if not .Values.secrets.databaseURL -}}
{{- fail "set secrets.existingSecret, or secrets.databaseURL (cocon_app) and secrets.masterKey" -}}
{{- end -}}
{{- if and .Values.migrations.enabled (not .Values.secrets.migrationDatabaseURL) -}}
{{- fail "secrets.migrationDatabaseURL (cocon_owner) is required while migrations.enabled is true" -}}
{{- end -}}
{{- end -}}
{{- if and .Values.blobs.s3.bucket .Values.blobs.existingClaim -}}
{{- fail "set blobs.s3.bucket or blobs.existingClaim, not both" -}}
{{- end -}}
{{- end -}}

{{/* Environment shared by api, worker and scheduler. */}}
{{- define "cocon.env" -}}
- name: COCON_DATABASE_URL
  valueFrom:
    secretKeyRef: {name: {{ include "cocon.secretName" . }}, key: database-url}
- name: COCON_MASTER_KEY
  valueFrom:
    secretKeyRef: {name: {{ include "cocon.secretName" . }}, key: master-key, optional: true}
- name: COCON_MASTER_KEY_PREVIOUS
  valueFrom:
    secretKeyRef: {name: {{ include "cocon.secretName" . }}, key: master-key-previous, optional: true}
- name: COCON_PUBLIC_URL
  value: {{ .Values.publicURL | quote }}
- name: COCON_METRICS_ADDR
  value: "0.0.0.0:9464"
- name: COCON_LOG_LEVEL
  value: {{ .Values.logLevel | quote }}
{{- with .Values.httpAllowedCIDRs }}
- name: COCON_HTTP_ALLOWED_CIDRS
  value: {{ . | quote }}
{{- end }}
- name: TMPDIR
  value: /tmp
{{- if .Values.blobs.s3.bucket }}
- name: COCON_BLOB_S3_BUCKET
  value: {{ .Values.blobs.s3.bucket | quote }}
{{- with .Values.blobs.s3.prefix }}
- name: COCON_BLOB_S3_PREFIX
  value: {{ . | quote }}
{{- end }}
{{- with .Values.blobs.s3.endpoint }}
- name: COCON_BLOB_S3_ENDPOINT
  value: {{ . | quote }}
{{- end }}
{{- with .Values.blobs.s3.region }}
- name: COCON_BLOB_S3_REGION
  value: {{ . | quote }}
{{- end }}
{{- with .Values.blobs.s3.accessKeyID }}
- name: COCON_BLOB_S3_ACCESS_KEY_ID
  value: {{ . | quote }}
{{- end }}
- name: COCON_BLOB_S3_SECRET_ACCESS_KEY
  valueFrom:
    secretKeyRef: {name: {{ include "cocon.secretName" . }}, key: s3-secret-access-key, optional: true}
{{- else if .Values.blobs.existingClaim }}
- name: COCON_BLOB_DIR
  value: /data/blobs
{{- end }}
{{- with .Values.extraEnv }}
{{ toYaml . }}
{{- end }}
{{- end -}}

{{- define "cocon.volumeMounts" -}}
- name: tmp
  mountPath: /tmp
{{- if and .Values.blobs.existingClaim (not .Values.blobs.s3.bucket) }}
- name: blobs
  mountPath: /data/blobs
{{- end }}
{{- end -}}

{{- define "cocon.volumes" -}}
- name: tmp
  emptyDir: {}
{{- if and .Values.blobs.existingClaim (not .Values.blobs.s3.bucket) }}
- name: blobs
  persistentVolumeClaim:
    claimName: {{ .Values.blobs.existingClaim }}
{{- end }}
{{- end -}}

{{/*
Pod spec fields shared by every cocon pod. Hook pods (the migration Job) run
before the chart's ServiceAccount exists: they use the namespace's default
account, without a token like every cocon pod.
*/}}
{{- define "cocon.podCommon" -}}
{{- $root := .root | default . -}}
{{- if not .hook }}
serviceAccountName: {{ include "cocon.serviceAccountName" $root }}
{{- end }}
automountServiceAccountToken: false
{{- with $root.Values.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
securityContext:
  {{- toYaml $root.Values.podSecurityContext | nindent 2 }}
{{- with $root.Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with $root.Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with $root.Values.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

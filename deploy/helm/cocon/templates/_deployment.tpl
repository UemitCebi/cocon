{{/*
A cocon Deployment; call with (dict "root" $ "component" "api" "values" .Values.api).
*/}}
{{- define "cocon.deployment" -}}
{{- $root := .root -}}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "cocon.fullname" $root }}-{{ .component }}
  labels:
    {{- include "cocon.labels" $root | nindent 4 }}
    app.kubernetes.io/component: {{ .component }}
spec:
  {{- if not (and (eq .component "worker") .values.autoscaling.enabled) }}
  replicas: {{ .values.replicas }}
  {{- end }}
  revisionHistoryLimit: 5
  selector:
    matchLabels:
      {{- include "cocon.selectorLabels" (dict "root" $root "component" .component) | nindent 6 }}
  template:
    metadata:
      labels:
        {{- include "cocon.selectorLabels" (dict "root" $root "component" .component) | nindent 8 }}
        {{- with $root.Values.podLabels }}
        {{- toYaml . | nindent 8 }}
        {{- end }}
      annotations:
        {{- if not $root.Values.secrets.existingSecret }}
        # Restart on a changed chart-managed Secret (e.g. a master key rotation).
        checksum/secrets: {{ toJson $root.Values.secrets | sha256sum }}
        {{- end }}
        {{- with $root.Values.podAnnotations }}
        {{- toYaml . | nindent 8 }}
        {{- end }}
    spec:
      {{- include "cocon.podCommon" $root | nindent 6 }}
      {{- with $root.Values.topologySpreadConstraints }}
      topologySpreadConstraints:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      # Workers finish or hand back running node runs on SIGTERM (leases).
      terminationGracePeriodSeconds: {{ if eq .component "worker" }}60{{ else }}30{{ end }}
      containers:
        - name: {{ .component }}
          image: {{ include "cocon.image" $root }}
          imagePullPolicy: {{ $root.Values.image.pullPolicy }}
          args: ["serve", "--role={{ .component }}"]
          env:
            {{- include "cocon.env" $root | nindent 12 }}
            {{- if eq .component "worker" }}
            - name: COCON_WORKER_CONCURRENCY
              value: {{ .values.concurrency | quote }}
            {{- end }}
          ports:
            {{- if eq .component "api" }}
            - name: http
              containerPort: 8080
            {{- end }}
            - name: metrics
              containerPort: 9464
          {{- if eq .component "api" }}
          readinessProbe:
            httpGet: {path: /readyz, port: http}
            periodSeconds: 5
            failureThreshold: 3
          livenessProbe:
            httpGet: {path: /healthz, port: http}
            periodSeconds: 10
            failureThreshold: 6
          {{- else }}
          readinessProbe:
            httpGet: {path: /healthz, port: metrics}
            periodSeconds: 10
          livenessProbe:
            httpGet: {path: /healthz, port: metrics}
            periodSeconds: 10
            failureThreshold: 6
          {{- end }}
          securityContext:
            {{- toYaml $root.Values.securityContext | nindent 12 }}
          resources:
            {{- toYaml .values.resources | nindent 12 }}
          volumeMounts:
            {{- include "cocon.volumeMounts" $root | nindent 12 }}
      volumes:
        {{- include "cocon.volumes" $root | nindent 8 }}
{{- end -}}

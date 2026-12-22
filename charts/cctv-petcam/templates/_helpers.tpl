{{- define "petcam.name" -}}
{{- printf "%s-petcam" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- define "petcam.labels" -}}
app.kubernetes.io/name: {{ .Chart.Name }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}
{{- define "petcam.bus" -}}
- name: NATS_URL
  value: {{ .Values.nats.url | quote }}
- name: NATS_TOKEN
  valueFrom:
    secretKeyRef:
      name: {{ .Values.nats.secretName }}
      key: token
{{- end -}}
{{- define "petcam.database" -}}
- name: DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ .Values.database.secretName }}
      key: url
{{- end -}}
{{- define "petcam.security" -}}
allowPrivilegeEscalation: false
capabilities: {drop: ["ALL"]}
readOnlyRootFilesystem: true
{{- end -}}
{{- define "petcam.recorderLabels" -}}
{{- $root := first . -}}
app.kubernetes.io/name: {{ $root.Chart.Name }}
app.kubernetes.io/instance: {{ $root.Release.Name }}{{ if last . }}-b{{ end }}
{{- end -}}

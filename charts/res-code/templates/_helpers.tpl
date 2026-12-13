{{/*
Expand the name of the chart.
*/}}
{{- define "res-code.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end }}

{{/*
Create a default fully qualified app name. If the release name already contains
the chart name, the release name is used alone.
*/}}
{{- define "res-code.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Chart label value.
*/}}
{{- define "res-code.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end }}

{{/*
Selector labels.
*/}}
{{- define "res-code.selectorLabels" -}}
app.kubernetes.io/name: {{ include "res-code.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Common labels.
*/}}
{{- define "res-code.labels" -}}
helm.sh/chart: {{ include "res-code.chart" . }}
{{ include "res-code.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Build a name from the fullname and a suffix, respecting the 63-character limit.
Call with: (dict "root" . "suffix" "api")
*/}}
{{- define "res-code.resourceName" -}}
{{- printf "%s-%s" (include "res-code.fullname" .root) .suffix | trunc 63 | trimSuffix "-" -}}
{{- end }}

{{/*
Service account name.
*/}}
{{- define "res-code.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "res-code.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- default "default" .Values.serviceAccount.name -}}
{{- end -}}
{{- end }}

{{/*
Application image reference.
*/}}
{{- define "res-code.image" -}}
{{- printf "%s:%s" .Values.image.repository (default .Chart.AppVersion .Values.image.tag) -}}
{{- end }}

{{/*
Liquibase migration image reference.
*/}}
{{- define "res-code.migrationsImage" -}}
{{- printf "%s:%s" .Values.migrations.image.repository (default .Chart.AppVersion .Values.migrations.image.tag) -}}
{{- end }}

{{/*
Migration Job pod template. It is rendered here so its content can be hashed
into the Job name; Kubernetes Job pod templates are immutable, so reusing a
Job name across template changes would make helm upgrade fail.
*/}}
{{- define "res-code.migratePodTemplate" -}}
metadata:
  labels:
    {{- include "res-code.selectorLabels" . | nindent 4 }}
    app.kubernetes.io/component: migrate
spec:
  restartPolicy: Never
  serviceAccountName: {{ include "res-code.serviceAccountName" . }}
  automountServiceAccountToken: false
  securityContext:
    seccompProfile:
      type: RuntimeDefault
  {{- with .Values.imagePullSecrets }}
  imagePullSecrets:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  initContainers:
    - name: wait-for-postgres
      image: "{{ .Values.postgres.image.repository }}:{{ .Values.postgres.image.tag }}"
      imagePullPolicy: {{ .Values.postgres.image.pullPolicy }}
      command:
        - sh
        - -c
        - until pg_isready -d "$DATABASE_URL" >/dev/null 2>&1; do sleep 2; done
      envFrom:
        - secretRef:
            name: {{ include "res-code.databaseSecretName" . }}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
            - ALL
  containers:
    - name: liquibase
      image: "{{ include "res-code.migrationsImage" . }}"
      imagePullPolicy: {{ .Values.migrations.image.pullPolicy }}
      args:
        - update
      envFrom:
        - secretRef:
            name: {{ include "res-code.databaseSecretName" . }}
      {{- with .Values.migrations.resources }}
      resources:
        {{- toYaml . | nindent 8 }}
      {{- end }}
      securityContext:
        allowPrivilegeEscalation: false
        capabilities:
          drop:
            - ALL
{{- end }}

{{/*
Migration Job name. It includes a hash of the pod template and migration
values so any change creates a new Job instead of mutating an immutable one.
*/}}
{{- define "res-code.migrateJobName" -}}
{{- $hash := printf "%s\n%s" (include "res-code.migratePodTemplate" .) (toYaml .Values.migrations) | sha256sum | trunc 10 -}}
{{- include "res-code.resourceName" (dict "root" . "suffix" (printf "migrate-%s" $hash)) -}}
{{- end }}

{{/*
PostgreSQL namespace and resource names.
*/}}
{{- define "res-code.postgresNamespace" -}}
{{- default (printf "%s-postgres" .Release.Namespace) .Values.postgres.namespace -}}
{{- end }}

{{- define "res-code.postgresServiceName" -}}
{{- include "res-code.resourceName" (dict "root" . "suffix" "postgres") -}}
{{- end }}

{{- define "res-code.postgresSecretName" -}}
{{- include "res-code.postgresServiceName" . -}}
{{- end }}

{{- define "res-code.postgresHost" -}}
{{- printf "%s.%s.svc.cluster.local" (include "res-code.postgresServiceName" .) (include "res-code.postgresNamespace" .) -}}
{{- end }}

{{- define "res-code.databaseSecretName" -}}
{{- include "res-code.resourceName" (dict "root" . "suffix" "database") -}}
{{- end }}

{{- define "res-code.litmusSecretName" -}}
{{- default (include "res-code.resourceName" (dict "root" . "suffix" "litmus")) .Values.litmus.existingSecret -}}
{{- end }}

{{/*
PostgreSQL password: use the configured value, the live Secret on upgrade, or
generate one. It is called once from postgres-secrets.yaml so both Secrets in
that file share the same value on a fresh install.
*/}}
{{- define "res-code.postgresPassword" -}}
{{- if .Values.postgres.auth.password -}}
{{- .Values.postgres.auth.password -}}
{{- else -}}
{{- $secret := lookup "v1" "Secret" (include "res-code.postgresNamespace" .) (include "res-code.postgresSecretName" .) -}}
{{- if and $secret $secret.data (index $secret.data "POSTGRES_PASSWORD") -}}
{{- index $secret.data "POSTGRES_PASSWORD" | b64dec -}}
{{- else -}}
{{- randAlphaNum 24 -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Chart-wide validation.
*/}}
{{- define "res-code.validate" -}}
{{- if eq (include "res-code.postgresNamespace" .) .Release.Namespace -}}
{{- fail "postgres.namespace must be different from the release namespace" -}}
{{- end -}}
{{- end }}

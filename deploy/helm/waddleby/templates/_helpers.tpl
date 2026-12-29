{{- define "wb.name" -}}
{{- if gt (len .Release.Name) 38 -}}
wb-{{ .Release.Name | trunc 28 }}-{{ .Release.Name | sha256sum | trunc 8 }}
{{- else -}}
wb-{{ .Release.Name }}
{{- end -}}
{{- end -}}

{{- define "wb.labels" -}}
app.kubernetes.io/name: waddleby
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}

{{- define "wb.pod" -}}
serviceAccountName: {{ include "wb.name" .root }}
automountServiceAccountToken: false
enableServiceLinks: false
terminationGracePeriodSeconds: {{ if eq .uid 999 }}90{{ else }}45{{ end }}
{{- with .root.Values.images.pullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
securityContext:
  runAsNonRoot: true
  runAsUser: {{ .uid }}
  runAsGroup: {{ .uid }}
  fsGroup: {{ .uid }}
  fsGroupChangePolicy: OnRootMismatch
  seccompProfile: {type: RuntimeDefault}
{{- end -}}

{{- define "wb.harden" -}}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities: {drop: ["ALL"]}
{{- end -}}

{{- define "wb.claim" -}}
{{ default (printf "%s-%s" (include "wb.name" .root) .name) (index .root.Values.storage .name).existingClaim | quote }}
{{- end -}}

{{- /* Where the owner opens Waddleby. The gateway uses the same default. */}}
{{- define "wb.origin" -}}
{{ .Values.web.origin | default "http://127.0.0.1:8080" }}
{{- end -}}

{{- define "wb.validate" -}}
{{- $v := .Values -}}
{{- if not (has $v.storage.content.accessMode (list "ReadWriteMany" "ReadWriteOnce")) }}{{ fail "invalid content access mode" }}{{ end -}}
{{- if and $v.metrics.enabled (or (empty $v.metrics.namespace) (empty $v.metrics.podLabels)) }}{{ fail "metrics requires a scraper namespace and pod labels" }}{{ end -}}
{{- if or $v.web.proxyLabels $v.web.proxyNamespace }}
  {{- if not (and $v.web.proxyNamespace $v.web.proxyLabels $v.web.origin) }}{{ fail "set web.proxyNamespace, proxyLabels and HTTPS origin together" }}{{ end -}}
{{- end -}}
{{- if and $v.web.parentRefs (not (hasPrefix "https://" $v.web.origin)) }}{{ fail "web.parentRefs needs web.origin with your HTTPS address" }}{{ end -}}
{{- if and $v.web.parentRefs (not $v.web.proxyNamespace) }}{{ fail "web.parentRefs needs web.proxyNamespace and web.proxyLabels of the gateway's pods, or the network policies block it" }}{{ end -}}
{{- if not (or $v.network.dnsCIDR (and $v.network.dnsNamespace $v.network.dnsLabels)) }}{{ fail "DNS requires a namespace and pod labels or a resolver CIDR" }}{{ end -}}
{{- if and $v.network.dnsCIDR (not (hasSuffix "/32" $v.network.dnsCIDR)) }}{{ fail "dnsCIDR must be a single IPv4 /32" }}{{ end -}}
{{- /* Background work was off unless planBackground allowed it. Never start it without asking. */}}
{{- $before := "" -}}
{{- range dig "spec" "template" "spec" "containers" list (lookup "apps/v1" "Deployment" .Release.Namespace (printf "%s-agent" (include "wb.name" .))) }}
  {{- range .env }}{{ if eq .name "WADDLEBY_PLAN_BACKGROUND" }}{{ $before = .value }}{{ end }}{{ end }}
{{- end -}}
{{- if eq (toString (default $before (get $v "planBackground" | toString))) "false" }}{{ fail "background work now always runs on your ChatGPT plan: checks of connected apps, scheduled work, research and memory upkeep. Set planBackground: true to agree. usage.connectorChecks: false and usage.scheduledAI: false still turn off those two parts, and pausing in the app stops the rest" }}{{ end -}}
{{- $c := $v.connectors -}}
{{- range $app := list "google" "slack" }}
  {{- $old := index $c (printf "%sRedirectURI" $app) }}
  {{- $callback := printf "%s/oauth/%s/callback" (include "wb.origin" $) $app }}
  {{- if and $old (ne $old $callback) }}{{ fail (printf "connectors.%sRedirectURI is replaced by connectors.%s and web.origin. Set web.origin to the address where you open Waddleby and register %s/oauth/%s/callback" $app $app "<web.origin>" $app) }}{{ end }}
{{- end -}}
{{- if and (or $c.meetTopic $c.meetSubscription) (not (and (or $c.google $c.googleRedirectURI) $c.meetTopic $c.meetSubscription)) }}{{ fail "Meet requires Google OAuth, topic and subscription" }}{{ end -}}
{{- if and (or $c.google $c.googleRedirectURI $c.slack $c.slackRedirectURI $c.github $c.linear $c.notion $c.t3code $c.discord) (not $v.network.gatewayHTTPS) }}{{ fail "selected integrations need network.gatewayHTTPS" }}{{ end -}}
{{- with $c.apple }}{{ if and (or .team .keyID .weatherService) (not (and .team .keyID .weatherService $v.network.gatewayHTTPS)) }}{{ fail "Apple Weather and Maps need team, keyID, weatherService and network.gatewayHTTPS" }}{{ end }}{{ end -}}
{{- if and $c.homeassistant (not (or $v.network.gatewayHTTPS $v.network.homeAssistant.cidr)) }}{{ fail "Home Assistant needs network.homeAssistant.cidr or network.gatewayHTTPS" }}{{ end -}}
{{- $p := default dict $v.triageProvider -}}
{{- $private := (default dict $v.network.triage).cidr -}}
{{- if or (and $p.endpoint (not $p.model)) (and (or $p.model $private) (not $p.endpoint)) }}{{ fail "set triageProvider.endpoint and model together, and network.triage.cidr only with them" }}{{ end -}}
{{- if and (hasPrefix "http://" (default "" $p.endpoint)) (not $private) }}{{ fail "a triageProvider without HTTPS needs network.triage.cidr" }}{{ end -}}
{{- if and (or $v.push.topic $v.voice) (not $v.network.apiHTTPS) }}{{ fail "voice and push need network.apiHTTPS" }}{{ end -}}
{{- if and $v.push.topic (not (and (or $v.push.team $c.apple.team) $v.push.keyID)) }}{{ fail "push requires keyID, and team here or under connectors.apple" }}{{ end -}}
{{- end -}}

{{- /* Everything that is not public IPv4. browser/proxy.go has the same list. */}}
{{- define "wb.reserved" -}}
- 0.0.0.0/8
- 10.0.0.0/8
- 100.64.0.0/10
- 127.0.0.0/8
- 169.254.0.0/16
- 172.16.0.0/12
- 192.0.0.0/24
- 192.0.2.0/24
- 192.168.0.0/16
- 198.18.0.0/15
- 198.51.100.0/24
- 203.0.113.0/24
- 224.0.0.0/4
- 240.0.0.0/4
{{- range .Values.network.excludeCIDRs }}
- {{ . | quote }}
{{- end }}
{{- end -}}

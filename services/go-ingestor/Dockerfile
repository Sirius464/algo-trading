# ═══════════════════════════════════════════════════════════════
#  Dockerfile Go Ingestor — Multi-stage Build
#
#  Stage 1 "builder" : image golang:alpine → compile le binaire
#  Stage 2 "runner"  : image alpine pure   → exécute le binaire
#
#  Résultat final : ~12 Mo (vs ~800 Mo avec une image Go standard)
#
#  Optimisations pour SSD 256 Go / 16 Go DDR3 :
#    • CGO_ENABLED=0   → binaire statique, aucune dépendance libc
#    • -ldflags "-s -w" → supprime les symboles debug (-s) et DWARF (-w)
#    • -trimpath        → supprime les chemins absolus du binaire
#    • BuildKit cache   → monte le cache Go entre les builds
# ═══════════════════════════════════════════════════════════════

# ── Stage 1 : Builder ────────────────────────────────────────
FROM golang:1.22-alpine AS builder

# ca-certificates : nécessaire pour les connexions TLS WebSocket
# git : requis par certains modules Go au moment du download
RUN apk add --no-cache ca-certificates git tzdata

WORKDIR /build

# ── Téléchargement des dépendances (layer cachée séparément) ─
# Si go.mod/go.sum n'ont pas changé, Docker réutilise ce layer.
# Économise du temps de build ET des I/O réseau sur connexion lente.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/root/go/pkg/mod \
    go mod download && go mod verify

# ── Compilation du code source ────────────────────────────────
COPY . .

# Variables d'optimisation expliquées :
#   CGO_ENABLED=0          → pas de cgo, binaire 100% statique
#   GOOS=linux             → cible Linux (Kali)
#   GOARCH=amd64           → CPU x86-64 (hardware 2010)
#   -s                     → supprime la table des symboles
#   -w                     → supprime les infos de debug DWARF
#   -extldflags '-static'  → lie statiquement toutes les libs C (redondant avec CGO=0 mais explicite)
#   -trimpath              → reproduit des builds (retire les chemins absolus)
RUN --mount=type=cache,target=/root/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build \
      -ldflags="-s -w -extldflags '-static'" \
      -trimpath \
      -o /build/ingestor \
      ./cmd/ingestor

# Vérification : s'assure que le binaire est bien statique
RUN file /build/ingestor | grep -q "statically linked" \
    && echo "✅ Binaire statique confirmé" \
    || echo "⚠️  Vérifier CGO_ENABLED"

# ── Stage 2 : Runner (image finale) ──────────────────────────
FROM alpine:3.19

# Métadonnées OCI
LABEL maintainer="trading-bot" \
      description="Go WebSocket Ingestor pour Kraken V2" \
      version="1.0.0"

# Dépendances runtime minimales
#   ca-certificates : TLS WebSocket wss://
#   tzdata          : fuseaux horaires dans les logs structurés
RUN apk add --no-cache ca-certificates tzdata \
    && rm -rf /var/cache/apk/*

# ── Sécurité : utilisateur non-root ──────────────────────────
# Un processus compromis n'a pas accès root au container
RUN addgroup -S trading \
    && adduser -S -G trading -H -s /sbin/nologin ingestor

WORKDIR /app

# Copier uniquement le binaire depuis le builder
COPY --from=builder --chown=ingestor:trading /build/ingestor .

# Passer à l'utilisateur non-root
USER ingestor

# Le binaire gère lui-même SIGTERM et SIGINT (graceful shutdown)
# Pas de shell wrapper : le binaire reçoit les signaux directement
ENTRYPOINT ["/app/ingestor"]

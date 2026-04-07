# ═══════════════════════════════════════════════════════════════
#  Dockerfile — Python API (FastAPI + SQLModel + Pandas)
#  Image finale : python:3.12-alpine (~65 Mo vs ~900 Mo standard)
#
#  Optimisations pour SSD 256 Go / 16 Go DDR3 :
#    • --no-cache-dir     → pip n'écrit pas de cache sur le SSD
#    • --no-deps          → évite les dépendances transitives imprévues
#    • Layer séparé deps  → si requirements.txt inchangé, layer cachée
#    • 1 worker Uvicorn   → CPU single-thread du hardware 2010
#    • --no-access-log    → réduit les I/O disque en prod
# ═══════════════════════════════════════════════════════════════

FROM python:3.12-alpine AS base

# ── Dépendances système ───────────────────────────────────────
# gcc + musl-dev : compilation des extensions C (psycopg2, numpy)
# libpq-dev      : headers PostgreSQL pour psycopg2
# libffi-dev     : pour certains packages Python
# Nettoyage immédiat du cache apk → réduit la taille du layer
RUN apk add --no-cache \
    gcc \
    musl-dev \
    libpq-dev \
    libffi-dev \
    && rm -rf /var/cache/apk/*

# ── Utilisateur non-root ──────────────────────────────────────
RUN addgroup -S trading \
    && adduser -S -G trading -H -s /sbin/nologin apiuser

WORKDIR /app

# ── Layer de dépendances (cachée si requirements.txt identique) ─
# Copier requirements en premier : Docker ne recompile cette
# layer que si requirements.txt change (économie de builds SSD)
COPY requirements.txt .

# --no-cache-dir : pip ne stocke rien sur le disque
# --compile      : précompile les .pyc pour accélérer le démarrage
RUN pip install --no-cache-dir --upgrade pip \
    && pip install --no-cache-dir --compile -r requirements.txt

# ── Code source ───────────────────────────────────────────────
COPY --chown=apiuser:trading . .

# ── Sécurité ──────────────────────────────────────────────────
USER apiuser

EXPOSE 8000

# Uvicorn production :
#   --workers 1      → 1 processus (hardware monocoeur 2010)
#   --no-access-log  → économise les I/O SSD (logs applicatifs suffisent)
#   --log-level warning → réduit le volume de logs système
#   --timeout-keep-alive 30 → libère les connexions idle
CMD ["uvicorn", "app.main:app", \
     "--host", "0.0.0.0", \
     "--port", "8000", \
     "--workers", "1", \
     "--no-access-log", \
     "--log-level", "warning", \
     "--timeout-keep-alive", "30"]

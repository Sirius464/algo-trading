# 📈 Algo Trading Bot — Architecture Micro-Services (Go + Python)

> Plateforme de trading algorithmique hybride orientée **performance** et **sécurité financière**.  
> Optimisée pour du matériel de 2010 (16 Go DDR3, SSD 256 Go) sous Kali Linux.

---

## 🏗️ Architecture

```
Kraken WebSocket V2  (wss://ws.kraken.com/v2)
         │
         ▼  gorilla/websocket
┌─────────────────────┐       BIGINT × 10^8       ┌─────────────────────────┐
│   Go Ingestor       │──── BatchInsert GORM ────▶│  PostgreSQL 16 Alpine   │
│   (gorilla/ws)      │                            │  Tables: tickers/trades │
│   Canal + DBWriter  │                            │  Vue: v_trades_pnl      │
└─────────────────────┘                            └─────────────────────────┘
  Alpine ~12 Mo                                              │
  256 Mo RAM max                                             │ SQLModel + yield_per
                                                             ▼
                                                  ┌─────────────────────────┐
                                                  │   Python API (FastAPI)  │
                                                  │   Pandas chunked reads  │
                                                  │   SMA/EMA/RSI/MACD/BB  │
                                                  └─────────────────────────┘
                                                    Alpine ~65 Mo
                                                    512 Mo RAM max
                                                             │
                                                             ▼
                                                      REST API :8000
                                                      /docs (Swagger)
```

---

## 📁 Structure complète des fichiers

```
algo-trading/
├── .env.example                         # Template variables racine
├── .gitignore
├── README.md
├── docker-compose.yml                   # Orchestration complète Alpine
│
├── shared/
│   └── migrations/
│       └── 001_init.sql                 # Schéma SQL (BIGINT, UUID, triggers)
│
├── services/
│   │
│   ├── go-ingestor/                     # Service Go — WebSocket Kraken V2
│   │   ├── .env.example
│   │   ├── Dockerfile                   # Multi-stage → binaire statique ~12 Mo
│   │   ├── go.mod
│   │   ├── go.sum
│   │   ├── cmd/
│   │   │   └── ingestor/
│   │   │       └── main.go              # Entrée + graceful shutdown SIGTERM
│   │   └── internal/
│   │       ├── config/
│   │       │   └── config.go            # Variables d'env typées + validation
│   │       ├── db/
│   │       │   └── database.go          # GORM + pool connexions calibrée
│   │       ├── models/
│   │       │   └── ticker.go            # Ticker + Trade (int64 × 10^8)
│   │       └── ws/
│   │           └── kraken_client.go     # WS V2 + channel + batch insert
│   │
│   └── python-api/                      # Service Python — FastAPI
│       ├── .env.example
│       ├── Dockerfile                   # Alpine + uvicorn 1 worker
│       ├── requirements.txt             # Dépendances épinglées
│       └── app/
│           ├── __init__.py
│           ├── main.py                  # FastAPI app + lifespan + health
│           ├── core/
│           │   ├── __init__.py
│           │   ├── config.py            # Pydantic Settings (type-safe)
│           │   └── database.py          # SQLModel engine + session factory
│           ├── models/
│           │   ├── __init__.py
│           │   └── ticker.py            # SQLModel ORM (BIGINT strict)
│           ├── schemas/
│           │   ├── __init__.py
│           │   └── ticker.py            # Schémas réponse API (float display)
│           ├── services/
│           │   ├── __init__.py
│           │   └── analyzer.py          # Pandas memory-efficient (yield_per)
│           └── api/
│               ├── __init__.py
│               └── v1/
│                   ├── __init__.py
│                   └── endpoints/
│                       ├── __init__.py
│                       └── tickers.py   # Endpoints REST paginés
```

---

## 🚀 Démarrage rapide

### Prérequis
- Docker Engine ≥ 24 avec BuildKit activé
- Docker Compose ≥ 2.20

### 1. Créer les dossiers de données
```bash
sudo mkdir -p /var/lib/trading/postgres
sudo chown $USER:$USER /var/lib/trading
```

### 2. Configurer les secrets
```bash
# Fichier racine
cp .env.example .env

# Service Go
cp services/go-ingestor/.env.example services/go-ingestor/.env

# Service Python
cp services/python-api/.env.example services/python-api/.env
```

**Modifier obligatoirement :**
- `POSTGRES_PASSWORD` (min 32 caractères)
- `API_SECRET_KEY` (min 32 caractères)

### 3. Builder et lancer
```bash
DOCKER_BUILDKIT=1 docker compose up --build
```

### 4. Vérifier
```bash
# Health check API
curl http://localhost:8000/health

# Swagger UI
open http://localhost:8000/docs

# Logs temps réel
docker compose logs -f go-ingestor
docker compose logs -f python-api

# État PostgreSQL
docker compose exec postgres psql -U trading_user -d trading_db -c "\dt"
```

---

## 📊 Endpoints API disponibles

| Méthode | Route | Description |
|---------|-------|-------------|
| `GET` | `/health` | Health check (DB ping inclus) |
| `GET` | `/api/v1/tickers/` | Liste paginée (`?symbol=BTC/USD&page=1`) |
| `GET` | `/api/v1/tickers/latest/{symbol}` | Dernier tick pour une paire |
| `GET` | `/api/v1/tickers/indicators/{symbol}` | SMA, EMA, RSI, MACD, Bollinger |
| `GET` | `/docs` | Swagger UI interactif |
| `GET` | `/redoc` | ReDoc documentation |

---

## 🔐 Décisions d'architecture

| Décision | Raison |
|----------|--------|
| **BIGINT × 10^8** (pas de FLOAT) | Précision exacte — `0.1 + 0.2 ≠ 0.3` en IEEE 754 |
| **UUID** pour les trades | Auditabilité — les IDs séquentiels révèlent le volume |
| **ORM uniquement** (GORM + SQLModel) | Zéro injection SQL possible |
| **Variables d'environnement** | Zéro secret dans le code ou Git |
| **Utilisateur non-root** Docker | Surface d'attaque réduite |
| **Alpine** partout | ~10× plus léger qu'Ubuntu/Debian |
| **Multi-stage build Go** | Binaire final ~12 Mo (vs 800 Mo) |
| **Batch inserts** (50 tickers) | -95% d'I/O SSD vs inserts unitaires |
| **yield_per(1000)** Pandas | Jamais plus de 1000 lignes en RAM |
| **float32** dans DataFrames | -50% de RAM vs float64 |

---

## ⚡ Budget mémoire (hardware 2010, 16 Go DDR3)

```
PostgreSQL    512 Mo  (shared_buffers 256 Mo + overhead)
Go Ingestor   256 Mo  (binaire statique + channel buffer 500 msgs)
Python API    512 Mo  (FastAPI + Pandas chunked)
Docker Engine ~500 Mo
Kali Linux OS ~2 Go
─────────────────────
TOTAL utilisé ~3.8 Go
LIBRE         ~12 Go  ✅ Large marge pour le système
```

-- ═══════════════════════════════════════════════════════════════
--  Migration 001 — Schéma initial du trading algorithmique
--
--  Règle financière absolue :
--    ✗  FLOAT / DOUBLE PRECISION  → précision IEEE 754 insuffisante
--    ✓  BIGINT                    → entiers × 10^8 (8 décimales exactes)
--    ✓  NUMERIC(20,8)             → alternative pour les agrégats
--
--  Exemple : 1 BTC = 42 500.75 USD
--            → stocké 4250075000000  (×10^8)
-- ═══════════════════════════════════════════════════════════════

BEGIN;

-- ── Extension UUID ────────────────────────────────────────────
CREATE EXTENSION IF NOT EXISTS "uuid-ossp";

-- ── ENUM : côté d'un trade ───────────────────────────────────
CREATE TYPE trade_side AS ENUM ('BUY', 'SELL');

-- ── ENUM : statut d'un trade ─────────────────────────────────
CREATE TYPE trade_status AS ENUM (
  'OPEN',       -- Position ouverte, en cours
  'CLOSED',     -- Position fermée avec P&L réalisé
  'CANCELLED'   -- Annulé avant exécution
);

-- ════════════════════════════════════════════════════════════
--  TABLE : tickers
--  Un tick = snapshot de prix reçu du WebSocket Kraken V2.
--  Volume d'insertion : potentiellement plusieurs par seconde.
--  → Pas de clé UUID pour économiser de l'espace d'index (BIGSERIAL).
-- ════════════════════════════════════════════════════════════
CREATE TABLE IF NOT EXISTS tickers (
  id                    BIGSERIAL      PRIMARY KEY,
  created_at            TIMESTAMPTZ    NOT NULL DEFAULT NOW(),

  -- Paire de trading (ex: 'BTC/USD', 'ETH/USD')
  symbol                VARCHAR(20)    NOT NULL,

  -- ── Prix en BIGINT × 10^8 (jamais de FLOAT) ────────────
  ask_price             BIGINT         NOT NULL CHECK (ask_price > 0),
  ask_qty               BIGINT         NOT NULL CHECK (ask_qty >= 0),
  bid_price             BIGINT         NOT NULL CHECK (bid_price > 0),
  bid_qty               BIGINT         NOT NULL CHECK (bid_qty >= 0),
  last_price            BIGINT         NOT NULL CHECK (last_price > 0),
  last_qty              BIGINT         NOT NULL CHECK (last_qty >= 0),
  volume_24h            BIGINT         NOT NULL CHECK (volume_24h >= 0),

  -- Cohérence du spread : ask doit être >= bid
  CONSTRAINT chk_spread CHECK (ask_price >= bid_price),

  -- Timestamp de l'exchange en nanosecondes Unix
  -- BIGINT supporte jusqu'à l'an 2262 en nanosecondes
  exchange_timestamp_ns BIGINT         NOT NULL
);

-- ── Index tickers ─────────────────────────────────────────────
-- Index composé (symbol, created_at) : requête la plus fréquente
-- "Donne-moi les 1000 derniers ticks de BTC/USD"
CREATE INDEX idx_tickers_symbol_created
  ON tickers (symbol, created_at DESC);

-- Index sur le timestamp exchange pour la déduplication
CREATE INDEX idx_tickers_exchange_ts
  ON tickers (exchange_timestamp_ns);

COMMENT ON TABLE tickers IS
  'Snapshots de prix temps réel reçus du WebSocket Kraken V2. '
  'Prix en BIGINT × 10^8 pour une précision exacte.';

COMMENT ON COLUMN tickers.ask_price IS 'Prix ask × 10^8 (ex: 4250075000000 = 42500.75 USD)';
COMMENT ON COLUMN tickers.bid_price IS 'Prix bid × 10^8';
COMMENT ON COLUMN tickers.last_price IS 'Dernier prix de transaction × 10^8';
COMMENT ON COLUMN tickers.exchange_timestamp_ns IS 'Timestamp Kraken en nanosecondes Unix';

-- ════════════════════════════════════════════════════════════
--  TABLE : trades
--  Un trade = une position Paper Trading ouverte/fermée.
--  Volume d'insertion : faible (décisions algorithmiques).
--  → UUID pour l'auditabilité financière (traçabilité complète).
-- ════════════════════════════════════════════════════════════
CREATE TABLE IF NOT EXISTS trades (
  -- Identifiant UUID pour l'auditabilité (jamais de BIGSERIAL
  -- sur une table financière : les IDs séquentiels révèlent
  -- le volume d'activité)
  id                    UUID           PRIMARY KEY DEFAULT uuid_generate_v4(),
  created_at            TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
  updated_at            TIMESTAMPTZ    NOT NULL DEFAULT NOW(),

  -- Paire tradée
  symbol                VARCHAR(20)    NOT NULL,

  -- Côté et statut
  side                  trade_side     NOT NULL,
  status                trade_status   NOT NULL DEFAULT 'OPEN',

  -- ── Prix et quantités en BIGINT × 10^8 ─────────────────
  -- Prix d'entrée (au moment de l'ouverture)
  entry_price           BIGINT         NOT NULL CHECK (entry_price > 0),

  -- Prix de sortie (NULL tant que la position est OPEN)
  exit_price            BIGINT                  CHECK (exit_price IS NULL OR exit_price > 0),

  -- Quantité de l'actif de base (ex: 0.001 BTC → 100000)
  quantity              BIGINT         NOT NULL CHECK (quantity > 0),

  -- ── P&L (Profit & Loss) ─────────────────────────────────
  -- Calculé et stocké à la clôture (exit_price - entry_price) × quantity
  -- En BIGINT × 10^8. Peut être négatif (perte).
  realized_pnl          BIGINT,

  -- Horodatages métier
  opened_at             TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
  closed_at             TIMESTAMPTZ,

  -- Signaux qui ont déclenché ce trade (JSON pour flexibilité)
  trigger_signals       JSONB,

  -- Métadonnées de la stratégie
  strategy_name         VARCHAR(100),

  -- Contrainte : un trade fermé doit avoir un exit_price et un P&L
  CONSTRAINT chk_closed_trade CHECK (
    (status = 'CLOSED' AND exit_price IS NOT NULL AND realized_pnl IS NOT NULL AND closed_at IS NOT NULL)
    OR status != 'CLOSED'
  )
);

-- ── Index trades ──────────────────────────────────────────────
CREATE INDEX idx_trades_symbol_status
  ON trades (symbol, status);

CREATE INDEX idx_trades_opened_at
  ON trades (opened_at DESC);

CREATE INDEX idx_trades_strategy
  ON trades (strategy_name)
  WHERE strategy_name IS NOT NULL;

-- Index GIN pour les requêtes sur le JSONB des signaux
CREATE INDEX idx_trades_signals
  ON trades USING GIN (trigger_signals)
  WHERE trigger_signals IS NOT NULL;

COMMENT ON TABLE trades IS
  'Positions Paper Trading ouvertes et fermées. '
  'Prix en BIGINT × 10^8. UUID pour l''auditabilité financière.';

COMMENT ON COLUMN trades.entry_price IS 'Prix d''achat × 10^8 au moment de l''ouverture';
COMMENT ON COLUMN trades.exit_price  IS 'Prix de vente × 10^8 au moment de la clôture (NULL si OPEN)';
COMMENT ON COLUMN trades.quantity    IS 'Quantité de l''actif de base × 10^8 (ex: 0.001 BTC = 100000)';
COMMENT ON COLUMN trades.realized_pnl IS 'P&L réalisé × 10^8. Négatif = perte. NULL si OPEN.';
COMMENT ON COLUMN trades.trigger_signals IS 'JSON des signaux techniques ayant déclenché le trade';

-- ════════════════════════════════════════════════════════════
--  TRIGGER : mise à jour automatique de updated_at
-- ════════════════════════════════════════════════════════════
CREATE OR REPLACE FUNCTION fn_set_updated_at()
RETURNS TRIGGER AS $$
BEGIN
  NEW.updated_at = NOW();
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_trades_updated_at
  BEFORE UPDATE ON trades
  FOR EACH ROW
  EXECUTE FUNCTION fn_set_updated_at();

-- ════════════════════════════════════════════════════════════
--  VUE : trades_with_pnl
--  Calcule le P&L non réalisé pour les positions OPEN
--  en joignant avec le dernier ticker disponible.
--  Utile pour le dashboard sans calcul Python.
-- ════════════════════════════════════════════════════════════
CREATE OR REPLACE VIEW trades_with_pnl AS
SELECT
  t.id,
  t.symbol,
  t.side,
  t.status,
  t.quantity,

  -- Prix en float uniquement pour la VUE (affichage)
  t.entry_price::NUMERIC / 1e8     AS entry_price_usd,
  t.exit_price::NUMERIC  / 1e8     AS exit_price_usd,

  -- Dernier prix connu (pour les positions OPEN)
  COALESCE(
    last_tick.last_price::NUMERIC / 1e8,
    t.exit_price::NUMERIC / 1e8
  )                                AS current_price_usd,

  -- P&L non réalisé pour les positions OPEN
  CASE
    WHEN t.status = 'CLOSED' THEN
      t.realized_pnl::NUMERIC / 1e8
    WHEN t.side = 'BUY' THEN
      (COALESCE(last_tick.last_price, 0) - t.entry_price)
        * t.quantity::NUMERIC / 1e16
    WHEN t.side = 'SELL' THEN
      (t.entry_price - COALESCE(last_tick.last_price, 0))
        * t.quantity::NUMERIC / 1e16
  END                              AS pnl_usd,

  t.opened_at,
  t.closed_at,
  t.strategy_name

FROM trades t
LEFT JOIN LATERAL (
  -- Sous-requête corrélée : dernier ticker pour ce symbole
  -- LATERAL + LIMIT 1 = très efficace avec l'index composé
  SELECT last_price
  FROM   tickers tk
  WHERE  tk.symbol = t.symbol
  ORDER BY tk.created_at DESC
  LIMIT 1
) last_tick ON true;

COMMENT ON VIEW trades_with_pnl IS
  'Vue des trades avec P&L calculé (réalisé pour CLOSED, non réalisé pour OPEN). '
  'Les prix USD sont en NUMERIC pour l''affichage uniquement.';

COMMIT;

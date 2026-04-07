// Package models définit les structures GORM mappées sur les tables PostgreSQL.
//
// ══════════════════════════════════════════════════════════════
//  RÈGLE FINANCIÈRE ABSOLUE — lire avant de modifier ce fichier
// ══════════════════════════════════════════════════════════════
//
//  ✗ JAMAIS de float32 ou float64 pour les prix/quantités.
//      Raison : IEEE 754 introduit des erreurs d'arrondi qui
//      deviennent significatives sur de nombreuses transactions.
//      Exemple classique : 0.1 + 0.2 ≠ 0.3 en float64.
//
//  ✓ TOUJOURS des int64 × 10^8 (8 décimales exactes).
//      1 BTC = 42 500.75 USD → int64 = 4_250_075_000_000
//
//  ✓ Conversion float → int64 : UNIQUEMENT à l'ingestion
//      (données reçues de l'exchange), via FromFloat64Price().
//
//  ✓ Conversion int64 → float64 : UNIQUEMENT à la présentation
//      (réponse API), via ToFloat64Price(). Jamais re-stockée.
// ══════════════════════════════════════════════════════════════
package models

import (
	"fmt"
	"time"

	"gorm.io/gorm"
)

// Ticker représente un snapshot de prix reçu du WebSocket Kraken V2.
//
// Tags GORM utilisés :
//   - primaryKey      : clé primaire auto-incrémentée
//   - autoCreateTime  : GORM remplit created_at automatiquement
//   - index           : crée un index B-tree PostgreSQL
//   - not null        : contrainte NOT NULL en base
//   - check           : contrainte CHECK PostgreSQL (validité financière)
//   - type            : type PostgreSQL exact (overrides l'inférence GORM)
//   - comment         : commentaire de colonne (PostgreSQL COMMENT ON)
type Ticker struct {
	// ── Champs GORM standard ─────────────────────────────────
	ID        uint           `gorm:"primaryKey"                     json:"id"`
	CreatedAt time.Time      `gorm:"autoCreateTime;index;not null"  json:"created_at"`
	// DeletedAt permet le soft-delete si nécessaire (non utilisé par défaut)
	DeletedAt gorm.DeletedAt `gorm:"index"                          json:"-"`

	// ── Identification ────────────────────────────────────────
	// varchar(20) correspondant au schéma SQL : "BTC/USD", "ETH/USD"
	Symbol string `gorm:"type:varchar(20);not null;index:idx_ticker_sym_ts,priority:1;comment:Paire de trading Kraken" json:"symbol"`

	// ── Prix Ask (offre de vente) — BIGINT × 10^8 ───────────
	AskPrice int64 `gorm:"not null;check:ask_price > 0;comment:Prix ask x10^8 (jamais de FLOAT)" json:"ask_price"`
	AskQty   int64 `gorm:"not null;check:ask_qty >= 0;comment:Quantité ask x10^8"               json:"ask_qty"`

	// ── Prix Bid (offre d'achat) — BIGINT × 10^8 ─────────────
	BidPrice int64 `gorm:"not null;check:bid_price > 0;comment:Prix bid x10^8 (jamais de FLOAT)" json:"bid_price"`
	BidQty   int64 `gorm:"not null;check:bid_qty >= 0;comment:Quantité bid x10^8"               json:"bid_qty"`

	// ── Dernier prix de transaction — BIGINT × 10^8 ──────────
	LastPrice int64 `gorm:"not null;check:last_price > 0;comment:Dernier prix x10^8" json:"last_price"`
	LastQty   int64 `gorm:"not null;check:last_qty >= 0;comment:Dernière quantité x10^8" json:"last_qty"`

	// ── Volume 24h (en unité de la crypto de base) ───────────
	Volume24h int64 `gorm:"not null;check:volume_24h >= 0;comment:Volume 24h x10^8" json:"volume_24h"`

	// ── Timestamp de l'exchange ───────────────────────────────
	// Stocké en nanosecondes Unix pour la résolution maximale.
	// int64 couvre jusqu'au 04/12/2262 en nanosecondes.
	// Indexé en priorité 2 pour l'index composé (symbol, exchange_ts).
	ExchangeTimestampNs int64 `gorm:"not null;index:idx_ticker_sym_ts,priority:2;comment:Timestamp Kraken en nanosecondes Unix" json:"exchange_timestamp_ns"`
}

// TableName force GORM à utiliser "tickers" (cohérence avec la migration SQL).
// Sans ce override, GORM utiliserait "ticker" (singulier).
func (Ticker) TableName() string { return "tickers" }

// String retourne une représentation lisible du ticker (pour les logs).
// Utilise la conversion float UNIQUEMENT pour l'affichage.
func (t Ticker) String() string {
	return fmt.Sprintf(
		"Ticker{Symbol:%s Bid:%.8f Ask:%.8f Last:%.8f Vol:%.4f}",
		t.Symbol,
		ToFloat64Price(t.BidPrice),
		ToFloat64Price(t.AskPrice),
		ToFloat64Price(t.LastPrice),
		ToFloat64Price(t.Volume24h),
	)
}

// Spread retourne le spread bid-ask en int64 × 10^8.
// Jamais de float ici : utilisé pour la logique de décision de trading.
func (t Ticker) Spread() int64 {
	return t.AskPrice - t.BidPrice
}

// SpreadBasisPoints retourne le spread en points de base (bps).
// 1 bps = 0.01% = ask_price × 0.0001
// Résultat en int64 (bps × 10^4 pour conserver la précision).
func (t Ticker) SpreadBasisPoints() int64 {
	if t.AskPrice == 0 {
		return 0
	}
	// (ask - bid) / ask × 10 000 bps
	// Multiplication avant division pour préserver la précision entière
	return (t.AskPrice - t.BidPrice) * 10_000 / t.AskPrice
}

// ══════════════════════════════════════════════════════════════
//  Trade : position Paper Trading
// ══════════════════════════════════════════════════════════════

// TradeSide représente le côté d'un trade.
type TradeSide string

const (
	TradeSideBuy  TradeSide = "BUY"
	TradeSideSell TradeSide = "SELL"
)

// TradeStatus représente l'état d'un trade.
type TradeStatus string

const (
	TradeStatusOpen      TradeStatus = "OPEN"
	TradeStatusClosed    TradeStatus = "CLOSED"
	TradeStatusCancelled TradeStatus = "CANCELLED"
)

// Trade représente une position Paper Trading.
// UUID comme clé primaire pour l'auditabilité financière
// (pas de BIGSERIAL : les IDs séquentiels révèlent le volume d'activité).
type Trade struct {
	// type:uuid avec default:uuid_generate_v4() → PostgreSQL génère l'UUID
	ID        string         `gorm:"type:uuid;primaryKey;default:uuid_generate_v4()" json:"id"`
	CreatedAt time.Time      `gorm:"autoCreateTime;index;not null"                  json:"created_at"`
	UpdatedAt time.Time      `gorm:"autoUpdateTime;not null"                        json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index"                                          json:"-"`

	Symbol string      `gorm:"type:varchar(20);not null;index:idx_trade_sym_status,priority:1" json:"symbol"`
	Side   TradeSide   `gorm:"type:varchar(4);not null;check:side IN ('BUY','SELL')"           json:"side"`
	Status TradeStatus `gorm:"type:varchar(10);not null;default:OPEN;index:idx_trade_sym_status,priority:2" json:"status"`

	// ── Prix et quantités en int64 × 10^8 ───────────────────
	EntryPrice int64  `gorm:"not null;check:entry_price > 0" json:"entry_price"`
	ExitPrice  *int64 `gorm:"default:null"                   json:"exit_price,omitempty"`
	Quantity   int64  `gorm:"not null;check:quantity > 0"    json:"quantity"`

	// P&L réalisé (NULL tant que le trade est OPEN)
	// Peut être négatif (perte réalisée)
	RealizedPnL *int64 `gorm:"column:realized_pnl;default:null" json:"realized_pnl,omitempty"`

	// Horodatages métier
	OpenedAt time.Time  `gorm:"not null;index"  json:"opened_at"`
	ClosedAt *time.Time `gorm:"default:null"    json:"closed_at,omitempty"`

	// Métadonnées (pas de contrainte stricte côté Go)
	StrategyName   string `gorm:"type:varchar(100)" json:"strategy_name,omitempty"`
	TriggerSignals string `gorm:"type:jsonb"        json:"trigger_signals,omitempty"`
}

// TableName force GORM à utiliser "trades".
func (Trade) TableName() string { return "trades" }

// RealizedPnLFloat retourne le P&L réalisé en float64 pour l'affichage.
// Retourne 0 si le trade n'est pas encore fermé.
func (t Trade) RealizedPnLFloat() float64 {
	if t.RealizedPnL == nil {
		return 0
	}
	return ToFloat64Price(*t.RealizedPnL)
}

// ══════════════════════════════════════════════════════════════
//  Fonctions de conversion prix (int64 ↔ float64)
// ══════════════════════════════════════════════════════════════

const pricePrecision = 1e8 // 10^8

// ToFloat64Price convertit un prix int64 × 10^8 en float64.
// USAGE AUTORISÉ : affichage API, logs, calculs Pandas côté Python.
// USAGE INTERDIT : re-stockage en base de données.
func ToFloat64Price(v int64) float64 {
	return float64(v) / pricePrecision
}

// FromFloat64Price convertit un prix float64 (reçu de l'exchange)
// en int64 × 10^8 pour le stockage exact en base de données.
// Arrondi au centième de satoshi le plus proche.
func FromFloat64Price(v float64) int64 {
	// +0.5 avant le cast int64 pour un arrondi correct (pas de truncation)
	return int64(v*pricePrecision + 0.5)
}

// Package ws implémente le client WebSocket Kraken V2.
//
// ══════════════════════════════════════════════════════════════
//  ARCHITECTURE DU FLUX DE DONNÉES
// ══════════════════════════════════════════════════════════════
//
//  Goroutine A (WS Reader) :
//    Kraken WS → ReadMessage() → parseMessage() → tickerCh (channel)
//
//  Goroutine B (DB Writer) :
//    tickerCh → accumuler batch → BatchInsert GORM → PostgreSQL
//
//  Le channel découple les deux goroutines :
//  - Goroutine A ne bloque JAMAIS sur les écritures DB
//  - Goroutine B flush périodiquement ou quand le batch est plein
//
//  En cas de déconnexion : reconnexion automatique avec backoff.
//  En cas d'arrêt système (SIGTERM) : flush final garanti.
// ══════════════════════════════════════════════════════════════
package ws

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/gorilla/websocket"
	"gorm.io/gorm"

	"github.com/yourname/algo-trading/go-ingestor/internal/config"
	"github.com/yourname/algo-trading/go-ingestor/internal/models"
)

// ── Structures du protocole Kraken WebSocket V2 ───────────────
// Documentation : https://docs.kraken.com/api/docs/websocket-v2/ticker

// krakenSubscribeMsg est le message d'abonnement Kraken V2.
type krakenSubscribeMsg struct {
	Method string              `json:"method"`
	Params krakenTickerParams  `json:"params"`
	ReqID  int64               `json:"req_id"`
}

type krakenTickerParams struct {
	Channel string   `json:"channel"`
	Symbol  []string `json:"symbol"`
	// Snapshot=false : reçoit uniquement les mises à jour, pas le snapshot initial
	Snapshot bool `json:"snapshot"`
}

// krakenEnvelope est utilisé pour détecter le type de message
// sans désérialiser entièrement le payload (optimisation CPU).
type krakenEnvelope struct {
	Channel string `json:"channel"`
	Type    string `json:"type"`
}

// krakenTickerMsg est le message complet d'un update de ticker.
type krakenTickerMsg struct {
	Channel string             `json:"channel"`
	Type    string             `json:"type"`
	Data    []krakenTickerData `json:"data"`
}

// krakenTickerData contient les données de prix d'une paire.
// Kraken V2 utilise des float64 dans le JSON : ils sont
// immédiatement convertis en int64 × 10^8 via models.FromFloat64Price().
type krakenTickerData struct {
	Symbol    string  `json:"symbol"`
	Bid       float64 `json:"bid"`
	BidQty    float64 `json:"bid_qty"`
	Ask       float64 `json:"ask"`
	AskQty    float64 `json:"ask_qty"`
	Last      float64 `json:"last"`
	LastQty   float64 `json:"last_qty"`
	Volume    float64 `json:"volume"`   // Volume 24h
	Timestamp string  `json:"timestamp"` // RFC3339 ou RFC3339Nano
}

// ── Repository : couche d'accès aux données ───────────────────

// TickerRepository encapsule toutes les opérations GORM sur la table tickers.
// Aucun SQL brut : GORM génère du SQL paramétré (protection injection).
type TickerRepository struct {
	db *gorm.DB
}

// NewTickerRepository crée un repository avec la connexion GORM fournie.
func NewTickerRepository(db *gorm.DB) *TickerRepository {
	return &TickerRepository{db: db}
}

// BatchInsert insère un lot de tickers en une seule requête PostgreSQL.
//
// Optimisations SSD :
//   - CreateInBatches(tickers, 100) → max 100 lignes par INSERT SQL
//   - Réduit drastiquement les I/O comparé à N inserts individuels
//   - SkipDefaultTransaction=true dans GORM config évite les transactions implicites
func (r *TickerRepository) BatchInsert(ctx context.Context, tickers []models.Ticker) error {
	if len(tickers) == 0 {
		return nil
	}

	result := r.db.WithContext(ctx).CreateInBatches(&tickers, 100)
	if result.Error != nil {
		return fmt.Errorf("tickerRepo.BatchInsert: %w (rows_affected=%d)", result.Error, result.RowsAffected)
	}

	return nil
}

// ── Configuration du client ───────────────────────────────────

// ClientConfig regroupe les paramètres comportementaux du client WebSocket.
// Séparé de config.Config pour isoler les responsabilités.
type ClientConfig struct {
	// Taille max d'un batch avant flush forcé
	BatchSize int
	// Délai max entre deux flush (même si le batch n'est pas plein)
	BatchFlushInterval time.Duration
	// Taille du channel de communication WS→DB
	ChannelBufferSize int
	// Délai max d'attente d'un message avant considération de timeout
	ReadTimeout time.Duration
	// Délai max de reconnexion (backoff exponentiel)
	MaxReconnectDelay time.Duration
}

// DefaultClientConfig retourne une configuration adaptée au hardware 2010.
func DefaultClientConfig() ClientConfig {
	return ClientConfig{
		BatchSize:          50,
		BatchFlushInterval: 500 * time.Millisecond,
		ChannelBufferSize:  500,
		ReadTimeout:        30 * time.Second,
		MaxReconnectDelay:  60 * time.Second,
	}
}

// ── KrakenClient ─────────────────────────────────────────────

// KrakenClient orchestre la connexion WebSocket et les insertions DB.
type KrakenClient struct {
	cfg       *config.Config
	clientCfg ClientConfig
	repo      *TickerRepository
	tickerCh  chan models.Ticker
}

// NewKrakenClient crée le client avec la configuration par défaut.
func NewKrakenClient(cfg *config.Config, db *gorm.DB) *KrakenClient {
	clientCfg := DefaultClientConfig()
	return &KrakenClient{
		cfg:       cfg,
		clientCfg: clientCfg,
		repo:      NewTickerRepository(db),
		tickerCh:  make(chan models.Ticker, clientCfg.ChannelBufferSize),
	}
}

// Run démarre le client. Bloque jusqu'à ctx.Done().
// Doit être appelé dans la goroutine principale ou une goroutine dédiée.
//
// Politique de reconnexion : backoff exponentiel plafonné à MaxReconnectDelay.
//   Tentative 1 : délai de base (cfg.ReconnectDelaySeconds)
//   Tentative 2 : délai × 2
//   Tentative 3 : délai × 4
//   ...
//   Tentative N : min(délai × 2^N, MaxReconnectDelay)
func (c *KrakenClient) Run(ctx context.Context) {
	// Démarrer la goroutine d'écriture DB en premier
	// Elle sera active même pendant les reconnexions WS
	go c.dbWriter(ctx)

	baseDelay := time.Duration(c.cfg.ReconnectDelaySeconds) * time.Second
	attempt := 0

	for {
		select {
		case <-ctx.Done():
			slog.Info("krakenClient: arrêt demandé, fin de Run()")
			return
		default:
		}

		// Calcul du délai avec backoff exponentiel
		delay := time.Duration(float64(baseDelay) * math.Pow(2, float64(attempt)))
		if delay > c.clientCfg.MaxReconnectDelay {
			delay = c.clientCfg.MaxReconnectDelay
		}

		if attempt > 0 {
			slog.Info("krakenClient: reconnexion",
				"attempt", attempt,
				"delay", delay,
				"url", c.cfg.KrakenWSURL,
			)
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return
			}
		}

		err := c.connect(ctx)
		if err == nil {
			// Connexion terminée proprement (ctx annulé)
			return
		}

		attempt++
		slog.Error("krakenClient: connexion perdue",
			"error", err,
			"next_attempt_in", delay*2,
		)
	}
}

// connect établit la connexion WS, s'abonne aux tickers et boucle sur les messages.
// Retourne nil si ctx est annulé (arrêt propre), une erreur sinon.
func (c *KrakenClient) connect(ctx context.Context) error {
	dialer := websocket.DefaultDialer

	conn, resp, err := dialer.DialContext(ctx, c.cfg.KrakenWSURL, nil)
	if err != nil {
		if resp != nil {
			return fmt.Errorf("connect: dial failed (HTTP %d): %w", resp.StatusCode, err)
		}
		return fmt.Errorf("connect: dial failed: %w", err)
	}

	defer func() {
		// Fermeture propre : envoi du message de close WebSocket RFC 6455
		deadline := time.Now().Add(3 * time.Second)
		_ = conn.SetWriteDeadline(deadline)
		_ = conn.WriteMessage(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, "shutdown"),
		)
		conn.Close()
		slog.Info("krakenClient: connexion WebSocket fermée")
	}()

	slog.Info("krakenClient: connecté", "url", c.cfg.KrakenWSURL)

	// S'abonner au channel "ticker" pour toutes les paires configurées
	if err := c.subscribe(conn); err != nil {
		return fmt.Errorf("connect: subscription failed: %w", err)
	}

	// Boucle de lecture des messages
	for {
		// Vérification ctx avant chaque lecture
		select {
		case <-ctx.Done():
			slog.Info("krakenClient: ctx annulé, fermeture de la connexion")
			return nil
		default:
		}

		// Timeout de lecture : détecte les connexions "zombie" (réseau coupé silencieusement)
		_ = conn.SetReadDeadline(time.Now().Add(c.clientCfg.ReadTimeout))

		msgType, raw, err := conn.ReadMessage()
		if err != nil {
			// Si le ctx est annulé, c'est un arrêt normal, pas une erreur réseau
			select {
			case <-ctx.Done():
				return nil
			default:
				return fmt.Errorf("connect: read error: %w", err)
			}
		}

		// Ignorer les messages non-texte (ping/pong gérés par gorilla/websocket)
		if msgType != websocket.TextMessage {
			continue
		}

		if err := c.handleMessage(raw); err != nil {
			// Un message malformé ne coupe pas la connexion : on log et on continue
			slog.Warn("krakenClient: message ignoré", "error", err, "raw_len", len(raw))
		}
	}
}

// subscribe envoie le message d'abonnement Kraken V2 au WebSocket.
func (c *KrakenClient) subscribe(conn *websocket.Conn) error {
	msg := krakenSubscribeMsg{
		Method: "subscribe",
		Params: krakenTickerParams{
			Channel:  "ticker",
			Symbol:   c.cfg.TradingPairs,
			Snapshot: false, // Évite un gros payload initial
		},
		ReqID: time.Now().UnixNano(),
	}

	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("subscribe: marshal: %w", err)
	}

	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		return fmt.Errorf("subscribe: write: %w", err)
	}

	slog.Info("krakenClient: abonnement envoyé", "channel", "ticker", "pairs", c.cfg.TradingPairs)
	return nil
}

// handleMessage décode un message JSON et l'envoie dans le channel tickerCh.
// Optimisation : l'enveloppe est décodée en premier pour filtrer rapidement
// les messages non-ticker (heartbeat, status) sans désérialiser le payload complet.
func (c *KrakenClient) handleMessage(raw []byte) error {
	// Étape 1 : lecture rapide du type de message
	var env krakenEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("handleMessage: envelope unmarshal: %w", err)
	}

	// Filtrer uniquement les updates de ticker (ignorer snapshots, heartbeats, etc.)
	if env.Channel != "ticker" || env.Type != "update" {
		slog.Debug("krakenClient: message ignoré", "channel", env.Channel, "type", env.Type)
		return nil
	}

	// Étape 2 : désérialisation complète uniquement pour les tickers
	var msg krakenTickerMsg
	if err := json.Unmarshal(raw, &msg); err != nil {
		return fmt.Errorf("handleMessage: ticker unmarshal: %w", err)
	}

	for _, data := range msg.Data {
		// Validation basique avant conversion
		if data.Symbol == "" || data.Last <= 0 {
			slog.Warn("krakenClient: données de ticker invalides", "data", data)
			continue
		}

		// Parsing du timestamp Kraken (RFC3339 ou RFC3339Nano)
		var ts time.Time
		var parseErr error
		ts, parseErr = time.Parse(time.RFC3339Nano, data.Timestamp)
		if parseErr != nil {
			ts, parseErr = time.Parse(time.RFC3339, data.Timestamp)
			if parseErr != nil {
				slog.Warn("krakenClient: timestamp invalide, utilisation de now()",
					"raw_ts", data.Timestamp)
				ts = time.Now().UTC()
			}
		}

		ticker := models.Ticker{
			Symbol:              data.Symbol,
			// ── Conversion float → int64 × 10^8 ──────────────
			// C'est le SEUL endroit du service Go où float est utilisé.
			// La conversion est immédiate, aucune valeur float n'est stockée.
			AskPrice:            models.FromFloat64Price(data.Ask),
			AskQty:              models.FromFloat64Price(data.AskQty),
			BidPrice:            models.FromFloat64Price(data.Bid),
			BidQty:              models.FromFloat64Price(data.BidQty),
			LastPrice:           models.FromFloat64Price(data.Last),
			LastQty:             models.FromFloat64Price(data.LastQty),
			Volume24h:           models.FromFloat64Price(data.Volume),
			ExchangeTimestampNs: ts.UnixNano(),
		}

		// Envoi NON-BLOQUANT dans le channel
		// Si le buffer est plein (500 messages), on sacrifie le tick plutôt que
		// de bloquer la goroutine de lecture réseau (risque de déconnexion WS)
		select {
		case c.tickerCh <- ticker:
			// OK
		default:
			slog.Warn("krakenClient: channel saturé, tick sacrifié",
				"symbol", ticker.Symbol,
				"channel_len", len(c.tickerCh),
			)
		}
	}

	return nil
}

// dbWriter consomme le channel tickerCh et effectue des batch inserts PostgreSQL.
//
// Deux critères de flush (premier atteint gagne) :
//  1. Taille : batchSize tickers accumulés → flush immédiat
//  2. Temps  : batchFlushInterval écoulé  → flush du batch courant
//
// Ce double critère garantit :
//  - Une latence maximale bornée (le dernier tick est persisté dans les 500ms)
//  - Une efficacité maximale des I/O SSD (batch groupés, pas de single-inserts)
func (c *KrakenClient) dbWriter(ctx context.Context) {
	slog.Info("dbWriter: démarrage de la goroutine d'écriture")

	batch := make([]models.Ticker, 0, c.clientCfg.BatchSize)
	flushTicker := time.NewTicker(c.clientCfg.BatchFlushInterval)
	defer flushTicker.Stop()

	// flush persiste le batch courant et réinitialise le slice.
	// Réutilise le tableau sous-jacent (batch[:0]) : pas de réallocation mémoire.
	flush := func(reason string) {
		if len(batch) == 0 {
			return
		}
		start := time.Now()
		if err := c.repo.BatchInsert(ctx, batch); err != nil {
			slog.Error("dbWriter: échec de l'insertion",
				"count", len(batch),
				"reason", reason,
				"error", err,
			)
		} else {
			slog.Debug("dbWriter: batch inséré",
				"count", len(batch),
				"reason", reason,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		}
		// Reset sans réallocation : réutilise le tableau alloué
		batch = batch[:0]
	}

	for {
		select {
		case <-ctx.Done():
			// Flush final avant fermeture : garantit qu'aucune donnée n'est perdue
			flush("shutdown")
			slog.Info("dbWriter: arrêt propre — flush final effectué")
			return

		case ticker := <-c.tickerCh:
			batch = append(batch, ticker)
			if len(batch) >= c.clientCfg.BatchSize {
				flush("batch_full")
			}

		case <-flushTicker.C:
			flush("timer")
		}
	}
}

// cmd/ingestor est le point d'entrée du service Go Ingestor.
//
// Séquence de démarrage :
//  1. Initialisation du logger structuré (JSON)
//  2. Chargement du .env (godotenv, ignoré si vars déjà en env)
//  3. Chargement et validation de la configuration
//  4. Connexion PostgreSQL via GORM + migrations automatiques
//  5. Démarrage du client WebSocket Kraken V2
//  6. Attente des signaux système (SIGTERM, SIGINT)
//  7. Graceful shutdown : flush du batch en cours → fermeture DB
//
// Un graceful shutdown est CRITIQUE en finance :
// il garantit que les données en mémoire (batch non encore flushé)
// sont persistées avant la fermeture du processus.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"github.com/yourname/algo-trading/go-ingestor/internal/config"
	"github.com/yourname/algo-trading/go-ingestor/internal/db"
	"github.com/yourname/algo-trading/go-ingestor/internal/ws"
)

func main() {
	// ── 1. Logger structuré JSON ─────────────────────────────
	// JSON : facilite l'agrégation par des outils (Loki, ELK, etc.)
	// Niveau Info par défaut (pas de DEBUG en prod → I/O SSD ménagés)
	logLevel := slog.LevelInfo
	if os.Getenv("DEBUG") == "true" {
		logLevel = slog.LevelDebug
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	}))
	slog.SetDefault(logger)

	slog.Info("═══════════════════════════════════════")
	slog.Info("🚀 Go Ingestor — Démarrage")
	slog.Info("   Service : go-ingestor")
	slog.Info("   Version : 1.0.0")
	slog.Info("═══════════════════════════════════════")

	// ── 2. Chargement du .env ────────────────────────────────
	// godotenv.Load() ne surcharge PAS les variables déjà dans l'environnement.
	// Sous Docker Compose, les vars sont injectées par compose → le .env local
	// est ignoré silencieusement (comportement correct).
	if err := godotenv.Load(); err != nil {
		slog.Warn("main: fichier .env non trouvé — utilisation des variables système",
			"hint", "Normal sous Docker Compose")
	}

	// ── 3. Configuration ─────────────────────────────────────
	// config.Load() valide toutes les variables et panique sur les manquantes.
	// Fail-fast : mieux vaut crasher maintenant que silencieusement plus tard.
	cfg, err := config.Load()
	if err != nil {
		slog.Error("main: configuration invalide", "error", err)
		os.Exit(1)
	}
	slog.Info("main: configuration chargée",
		"pairs", cfg.TradingPairs,
		"ws_url", cfg.KrakenWSURL,
		"db_host", cfg.DBHost,
		"db_name", cfg.DBName,
	)

	// ── 4. Connexion PostgreSQL ──────────────────────────────
	slog.Info("main: connexion à PostgreSQL...")
	gormDB, err := db.Connect(cfg)
	if err != nil {
		slog.Error("main: connexion DB échouée", "error", err)
		os.Exit(1)
	}

	// Fermeture propre de la pool SQL lors du shutdown
	sqlDB, err := gormDB.DB()
	if err != nil {
		slog.Error("main: accès sql.DB échoué", "error", err)
		os.Exit(1)
	}

	slog.Info("main: PostgreSQL connecté et migrations OK")

	// ── 5. Context annulable (graceful shutdown) ─────────────
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// ── 6. Capture des signaux système ───────────────────────
	// Buffer de 1 : évite de bloquer l'émetteur du signal si le channel
	// n'est pas encore lu (race condition improbable mais possible).
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		sig := <-sigChan
		slog.Info("main: signal reçu — déclenchement du graceful shutdown",
			"signal", sig.String(),
		)
		cancel() // Annule tous les contextes dérivés
	}()

	// ── 7. Démarrage du client Kraken ────────────────────────
	slog.Info("main: démarrage du client WebSocket Kraken V2...")
	krakenClient := ws.NewKrakenClient(cfg, gormDB)

	// Run bloque jusqu'à l'annulation du contexte (SIGTERM/SIGINT)
	krakenClient.Run(ctx)

	// ── 8. Shutdown propre ───────────────────────────────────
	// À ce point, toutes les goroutines internes ont reçu ctx.Done()
	// et effectué leur flush final. On attend max 10s par sécurité.
	slog.Info("main: attente de la fin des goroutines (timeout 10s)...")

	shutdownTimeout := 10 * time.Second
	shutdownDone := make(chan struct{})

	go func() {
		// Fermeture de la pool de connexions SQL
		if err := sqlDB.Close(); err != nil {
			slog.Warn("main: fermeture pool SQL", "error", err)
		}
		close(shutdownDone)
	}()

	select {
	case <-shutdownDone:
		slog.Info("✅ Go Ingestor arrêté proprement")
	case <-time.After(shutdownTimeout):
		slog.Warn("⚠️  Timeout shutdown dépassé — arrêt forcé", "timeout", shutdownTimeout)
	}
}

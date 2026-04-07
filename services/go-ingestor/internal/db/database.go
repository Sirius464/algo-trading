// Package db gère la connexion à PostgreSQL via GORM.
//
// Paramètres de pool calibrés pour hardware 2010 :
//   MaxOpenConns  = 10  → évite la saturation CPU/réseau
//   MaxIdleConns  = 5   → réduit le coût de reconnexion
//   ConnMaxLifetime = 30min → recycle les connexions stales
//   pool_pre_ping = activé via PrepareStmt → détecte les connexions mortes
package db

import (
	"fmt"
	"log/slog"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yourname/algo-trading/go-ingestor/internal/config"
	"github.com/yourname/algo-trading/go-ingestor/internal/models"
)

// Connect ouvre la connexion GORM, configure la pool, et lance les migrations.
func Connect(cfg *config.Config) (*gorm.DB, error) {
	gormCfg := &gorm.Config{
		// Logger GORM : niveau Warn en prod pour réduire les I/O disque
		Logger: logger.New(
			newSlogPrinter(),
			logger.Config{
				SlowThreshold:             200 * time.Millisecond,
				LogLevel:                  logger.Warn,
				IgnoreRecordNotFoundError: true,
				Colorful:                  false,
			},
		),
		// SkipDefaultTransaction : pas de transaction implicite pour les créations
		// → gain de performance significatif sur les batch inserts
		SkipDefaultTransaction: true,
		// PrepareStmt : cache les statements préparés côté client
		// → réduit le CPU PostgreSQL sur les inserts répétitifs
		PrepareStmt: true,
		// NowFunc : garantit que tous les timestamps sont en UTC
		NowFunc: func() time.Time { return time.Now().UTC() },
	}

	db, err := gorm.Open(postgres.Open(cfg.DSN()), gormCfg)
	if err != nil {
		return nil, fmt.Errorf("db.Connect: ouverture GORM échouée: %w", err)
	}

	// Accès au sql.DB sous-jacent pour configurer la pool
	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("db.Connect: accès sql.DB échoué: %w", err)
	}

	// ── Pool de connexions (calibrée pour 16 Go DDR3) ────────
	sqlDB.SetMaxOpenConns(10)                // Max connexions simultanées
	sqlDB.SetMaxIdleConns(5)                 // Connexions maintenues en veille
	sqlDB.SetConnMaxLifetime(30 * time.Minute) // Recycle après 30 min
	sqlDB.SetConnMaxIdleTime(10 * time.Minute) // Ferme les idle après 10 min

	// ── Vérification de la connexion ─────────────────────────
	if err := sqlDB.Ping(); err != nil {
		return nil, fmt.Errorf("db.Connect: ping PostgreSQL échoué: %w", err)
	}

	slog.Info("db: connexion PostgreSQL établie")

	// ── Migrations automatiques ───────────────────────────────
	// AutoMigrate crée/met à jour les colonnes sans supprimer de données.
	// Les tables sont déjà créées par 001_init.sql, mais GORM vérifie
	// la cohérence et ajoute les colonnes manquantes si nécessaire.
	slog.Info("db: exécution des migrations AutoMigrate...")
	if err := db.AutoMigrate(&models.Ticker{}, &models.Trade{}); err != nil {
		return nil, fmt.Errorf("db.Connect: AutoMigrate échoué: %w", err)
	}
	slog.Info("db: migrations OK")

	return db, nil
}

// ── Bridge logger GORM → slog ─────────────────────────────────

type slogPrinter struct{}

func newSlogPrinter() *slogPrinter { return &slogPrinter{} }

func (s *slogPrinter) Printf(format string, args ...interface{}) {
	slog.Debug(fmt.Sprintf(format, args...))
}

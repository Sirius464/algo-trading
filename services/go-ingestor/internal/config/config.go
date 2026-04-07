// Package config charge et valide toutes les variables d'environnement.
//
// Principe fail-fast : si une variable critique est manquante ou invalide,
// le programme panique au démarrage plutôt que de fonctionner avec une
// configuration silencieusement incorrecte (risque financier).
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config regroupe toute la configuration du service ingestor.
// Toutes les valeurs sont lues depuis l'environnement, jamais codées en dur.
type Config struct {
	// ── Base de données ──────────────────────────────────────
	DBHost     string
	DBPort     int
	DBUser     string
	DBPassword string
	DBName     string
	DBSSLMode  string

	// ── Kraken WebSocket V2 ──────────────────────────────────
	KrakenWSURL  string
	TradingPairs []string

	// ── Comportement ─────────────────────────────────────────
	// Délai de base en secondes avant reconnexion (backoff exponentiel)
	ReconnectDelaySeconds int
}

// Load charge et valide la configuration depuis les variables d'environnement.
// Retourne une erreur si une validation échoue.
// Les variables obligatoires manquantes provoquent une panique (fail-fast).
func Load() (*Config, error) {
	dbPort, err := strconv.Atoi(getEnv("DB_PORT", "5432"))
	if err != nil || dbPort < 1 || dbPort > 65535 {
		return nil, fmt.Errorf("config: DB_PORT invalide (reçu: %q): %w", os.Getenv("DB_PORT"), err)
	}

	reconnect, err := strconv.Atoi(getEnv("RECONNECT_DELAY_SECONDS", "5"))
	if err != nil || reconnect < 1 {
		return nil, fmt.Errorf("config: RECONNECT_DELAY_SECONDS invalide: %w", err)
	}

	cfg := &Config{
		// Variables obligatoires : panique si absentes
		DBHost:     requireEnv("DB_HOST"),
		DBUser:     requireEnv("DB_USER"),
		DBPassword: requireEnv("DB_PASSWORD"),
		DBName:     requireEnv("DB_NAME"),

		// Variables avec valeurs par défaut
		DBPort:                dbPort,
		DBSSLMode:             getEnv("DB_SSL_MODE", "disable"),
		KrakenWSURL:           getEnv("KRAKEN_WS_URL", "wss://ws.kraken.com/v2"),
		TradingPairs:          parseCSV(getEnv("TRADING_PAIRS", "BTC/USD,ETH/USD")),
		ReconnectDelaySeconds: reconnect,
	}

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("config: validation échouée: %w", err)
	}

	return cfg, nil
}

// DSN retourne la chaîne de connexion PostgreSQL pour GORM.
func (c *Config) DSN() string {
	return fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s TimeZone=UTC",
		c.DBHost, c.DBPort, c.DBUser, c.DBPassword, c.DBName, c.DBSSLMode,
	)
}

// validate applique des règles métier sur la configuration chargée.
func (c *Config) validate() error {
	if len(c.TradingPairs) == 0 {
		return fmt.Errorf("TRADING_PAIRS ne peut pas être vide")
	}
	for _, p := range c.TradingPairs {
		if !strings.Contains(p, "/") {
			return fmt.Errorf("paire invalide %q : format attendu 'BASE/QUOTE' (ex: BTC/USD)", p)
		}
	}
	if !strings.HasPrefix(c.KrakenWSURL, "wss://") {
		return fmt.Errorf("KRAKEN_WS_URL doit commencer par wss:// (reçu: %q)", c.KrakenWSURL)
	}
	return nil
}

// ── Helpers ────────────────────────────────────────────────────

// getEnv retourne la valeur de la variable d'env ou le fallback.
func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// requireEnv panique si la variable d'env est absente ou vide.
// Utilisé pour les secrets critiques : mieux vaut crasher que continuer
// avec une mauvaise configuration sur un système financier.
func requireEnv(key string) string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		panic(fmt.Sprintf(
			"CONFIG CRITIQUE : variable d'environnement obligatoire manquante ou vide : %s\n"+
				"Vérifiez votre fichier .env ou les variables Docker Compose.", key,
		))
	}
	return v
}

// parseCSV découpe une chaîne CSV en slice de strings triméés.
func parseCSV(s string) []string {
	parts := strings.Split(s, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

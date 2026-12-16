package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"gorm.io/datatypes"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"next-ops/internal/report"
)

// Store is the Postgres persistence layer for investigations.
type Store struct {
	db *gorm.DB
}

// New ensures the target database exists, then connects with GORM and
// runs AutoMigrate.
func New(ctx context.Context, dsn string) (*Store, error) {
	if err := ensureDatabase(ctx, dsn); err != nil {
		return nil, err
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		return nil, fmt.Errorf("gorm open: %w", err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		return nil, fmt.Errorf("gorm db: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("postgres ping: %w", err)
	}

	sqlDB.SetMaxOpenConns(20)
	sqlDB.SetMaxIdleConns(5)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)

	if err := db.AutoMigrate(&Investigation{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto migrate: %w", err)
	}

	return &Store{db: db}, nil
}

// ensureDatabase connects to the default "postgres" database and creates
// the target database if it does not exist yet.
func ensureDatabase(ctx context.Context, dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("parse dsn: %w", err)
	}

	dbName := cfg.Database
	if dbName == "" || dbName == "postgres" {
		return nil
	}

	cfg.Database = "postgres"

	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer conn.Close(ctx)

	var exists bool
	err = conn.QueryRow(ctx,
		"SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)",
		dbName,
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check database: %w", err)
	}
	if exists {
		return nil
	}

	quoted := pgx.Identifier{dbName}.Sanitize()
	_, err = conn.Exec(ctx, "CREATE DATABASE "+quoted)
	if err != nil {
		return fmt.Errorf("create database %q: %w", dbName, err)
	}
	return nil
}

func (s *Store) Close() error {
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// ── Model ──────────────────────────────────────────────────────────────

type Investigation struct {
	ID string `gorm:"type:uuid;primaryKey" json:"id"`

	Source    string  `gorm:"not null;index" json:"source"`
	TriggerID *string `json:"trigger_id,omitempty"`
	GroupKey  *string `gorm:"index" json:"group_key,omitempty"`
	Mode      *string `gorm:"index" json:"mode,omitempty"` // "normal" | "burst"

	AlertCount        int                         `json:"alert_count"`
	AlertFingerprints datatypes.JSONSlice[string] `gorm:"type:jsonb" json:"alert_fingerprints,omitempty"`
	Alertnames        datatypes.JSONSlice[string] `gorm:"type:jsonb" json:"alertnames,omitempty"`
	Domain            *string                     `gorm:"index" json:"domain,omitempty"`
	Env               *string                     `gorm:"index" json:"env,omitempty"`
	Namespaces        datatypes.JSONSlice[string] `gorm:"type:jsonb" json:"namespaces,omitempty"`
	Services          datatypes.JSONSlice[string] `gorm:"type:jsonb" json:"services,omitempty"`
	Severities        datatypes.JSONSlice[string] `gorm:"type:jsonb" json:"severities,omitempty"`

	WorkerName *string `gorm:"index" json:"worker_name,omitempty"`
	Language   *string `json:"language,omitempty"`
	Status     string  `gorm:"not null;index" json:"status"`
	Confidence *string `gorm:"index" json:"confidence,omitempty"`

	Summary       *string                             `json:"summary,omitempty"`
	Findings      datatypes.JSONSlice[report.Finding] `gorm:"type:jsonb" json:"findings,omitempty"`
	RootCause     *string                             `json:"root_cause,omitempty"`
	OpenQuestions datatypes.JSONSlice[string]         `gorm:"type:jsonb" json:"open_questions,omitempty"`
	RawReport     string                              `gorm:"not null" json:"raw_report"`

	StartedAt   time.Time  `gorm:"not null;index" json:"started_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	DurationMs  int        `json:"duration_ms"`
}

func (Investigation) TableName() string { return "investigations" }

// ── CRUD ───────────────────────────────────────────────────────────────

func (s *Store) Save(ctx context.Context, inv *Investigation) (string, error) {
	if inv.ID == "" {
		inv.ID = uuid.NewString()
	}
	if err := s.db.WithContext(ctx).Create(inv).Error; err != nil {
		return "", fmt.Errorf("insert investigation: %w", err)
	}
	return inv.ID, nil
}

func (s *Store) Get(ctx context.Context, id string) (*Investigation, error) {
	var inv Investigation
	if err := s.db.WithContext(ctx).Where("id = ?", id).First(&inv).Error; err != nil {
		return nil, err
	}
	return &inv, nil
}

func (s *Store) List(ctx context.Context, limit int) ([]*Investigation, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []*Investigation
	if err := s.db.WithContext(ctx).
		Order("started_at DESC").
		Limit(limit).
		Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list investigations: %w", err)
	}
	return out, nil
}

// ── Filtered list ──────────────────────────────────────────────────────

type ListFilter struct {
	Domain     string
	Env        string
	Status     string
	Confidence string
	WorkerName string
	Limit      int
	Offset     int
}

type ListResult struct {
	Items  []*Investigation `json:"items"`
	Total  int64            `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

func (s *Store) ListWithFilter(ctx context.Context, f ListFilter) (*ListResult, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 20
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	q := s.db.WithContext(ctx).Model(&Investigation{})
	if f.Domain != "" {
		q = q.Where("domain = ?", f.Domain)
	}
	if f.Env != "" {
		q = q.Where("env = ?", f.Env)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.Confidence != "" {
		q = q.Where("confidence = ?", f.Confidence)
	}
	if f.WorkerName != "" {
		q = q.Where("worker_name = ?", f.WorkerName)
	}

	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, fmt.Errorf("count: %w", err)
	}

	var items []*Investigation
	if err := q.Order("started_at DESC").
		Limit(f.Limit).
		Offset(f.Offset).
		Find(&items).Error; err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}

	return &ListResult{Items: items, Total: total, Limit: f.Limit, Offset: f.Offset}, nil
}

// ── Stats ──────────────────────────────────────────────────────────────

type Stats struct {
	Total        int64            `json:"total"`
	ByStatus     map[string]int64 `json:"by_status"`
	ByConfidence map[string]int64 `json:"by_confidence"`
	ByDomain     map[string]int64 `json:"by_domain"`
}

func (s *Store) Stats(ctx context.Context) (*Stats, error) {
	st := &Stats{
		ByStatus:     map[string]int64{},
		ByConfidence: map[string]int64{},
		ByDomain:     map[string]int64{},
	}

	if err := s.db.WithContext(ctx).Model(&Investigation{}).Count(&st.Total).Error; err != nil {
		return nil, fmt.Errorf("count total: %w", err)
	}

	type keyCount struct {
		Key   string
		Count int64
	}

	var rows []keyCount

	if err := s.db.WithContext(ctx).Model(&Investigation{}).
		Select("status AS key, COUNT(*) AS count").
		Group("status").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("stats by status: %w", err)
	}
	for _, r := range rows {
		st.ByStatus[r.Key] = r.Count
	}

	rows = nil
	if err := s.db.WithContext(ctx).Model(&Investigation{}).
		Select("COALESCE(confidence, 'unknown') AS key, COUNT(*) AS count").
		Group("confidence").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("stats by confidence: %w", err)
	}
	for _, r := range rows {
		st.ByConfidence[r.Key] = r.Count
	}

	rows = nil
	if err := s.db.WithContext(ctx).Model(&Investigation{}).
		Select("COALESCE(domain, 'unknown') AS key, COUNT(*) AS count").
		Group("domain").Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("stats by domain: %w", err)
	}
	for _, r := range rows {
		st.ByDomain[r.Key] = r.Count
	}

	return st, nil
}

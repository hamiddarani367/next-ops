package chat

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/redis/go-redis/v9"

	"next-ops/internal/agent"
)

const (
	sessionPrefix   = "nextops:chat:"
	sessionTTL      = 6 * time.Hour  // ← کوتاه‌تر از 24h
	maxMessages     = 50             // ← سقف هر session
)

type Store struct {
	rdb *redis.Client
	ttl time.Duration
}

func NewStore(ctx context.Context) (*Store, error) {
	addr := os.Getenv("NEXTOPS_REDIS_ADDR")
	if addr == "" {
		addr = "localhost:6379"
	}

	rdb := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: os.Getenv("NEXTOPS_REDIS_PASSWORD"),
		DB:       0,
	})

	if err := rdb.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("redis ping (%s): %w", addr, err)
	}

	return &Store{rdb: rdb, ttl: sessionTTL}, nil
}

func (s *Store) Close() error {
	return s.rdb.Close()
}

func (s *Store) GetOrCreate(ctx context.Context, id string) (string, []agent.Message, error) {
	if id != "" {
		msgs, err := s.load(ctx, id)
		if err == nil {
			return id, msgs, nil
		}
		if !errors.Is(err, redis.Nil) {
			return "", nil, err
		}
	}
	return newID(), nil, nil
}

// Append pushes messages and trims the session to maxMessages,
// so a long chat can't grow unbounded.
func (s *Store) Append(ctx context.Context, id string, msgs ...agent.Message) error {
	if len(msgs) == 0 {
		return nil
	}

	key := sessionPrefix + id

	pipe := s.rdb.TxPipeline()
	for _, m := range msgs {
		raw, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("marshal message: %w", err)
		}
		pipe.RPush(ctx, key, raw)
	}

	// Keep only the most recent maxMessages.
	pipe.LTrim(ctx, key, -maxMessages, -1)

	// Refresh TTL on every append — active sessions stay alive,
	// idle ones expire.
	pipe.Expire(ctx, key, s.ttl)

	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) Delete(ctx context.Context, id string) error {
	return s.rdb.Del(ctx, sessionPrefix+id).Err()
}

func (s *Store) load(ctx context.Context, id string) ([]agent.Message, error) {
	raws, err := s.rdb.LRange(ctx, sessionPrefix+id, 0, -1).Result()
	if err != nil {
		return nil, err
	}
	if len(raws) == 0 {
		return nil, redis.Nil
	}

	msgs := make([]agent.Message, 0, len(raws))
	for _, raw := range raws {
		var m agent.Message
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return nil, fmt.Errorf("unmarshal message: %w", err)
		}
		msgs = append(msgs, m)
	}
	return msgs, nil
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
package infra

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// embeddingCachePrefix namespaces the cache's Redis keys.
const embeddingCachePrefix = "gateway:embcache:"

// EmbeddingCache keeps embedding vectors in Redis, one string key per vector, as little-endian
// float32 (768 dimensions take 3 KB). Every key expires after the TTL, so a model whose vectors
// change under the same name is picked up within it, and unused vectors do not stay forever.
type EmbeddingCache struct {
	client *goredis.Client
	ttl    time.Duration
}

// NewEmbeddingCache returns a cache whose entries live for ttl.
func NewEmbeddingCache(client *goredis.Client, ttl time.Duration) *EmbeddingCache {
	return &EmbeddingCache{client: client, ttl: ttl}
}

// Vectors returns the cached vector of each key, in order, with nil for a miss.
func (c *EmbeddingCache) Vectors(ctx context.Context, keys []string) ([][]float32, error) {
	redisKeys := make([]string, len(keys))
	for i, key := range keys {
		redisKeys[i] = embeddingCachePrefix + key
	}
	values, err := c.client.MGet(ctx, redisKeys...).Result()
	if err != nil {
		return nil, fmt.Errorf("read embedding cache: %w", err)
	}
	vectors := make([][]float32, len(keys))
	for i, value := range values {
		raw, ok := value.(string)
		if !ok {
			continue // nil: not cached
		}
		vector, err := decodeVector(raw)
		if err != nil {
			continue // a corrupt entry is a miss; the new vector overwrites it
		}
		vectors[i] = vector
	}
	return vectors, nil
}

// Store caches vectors under keys, in one round trip.
func (c *EmbeddingCache) Store(ctx context.Context, keys []string, vectors [][]float32) error {
	if len(keys) != len(vectors) {
		return fmt.Errorf("store embedding cache: %d keys for %d vectors", len(keys), len(vectors))
	}
	pipe := c.client.Pipeline()
	for i, key := range keys {
		pipe.Set(ctx, embeddingCachePrefix+key, encodeVector(vectors[i]), c.ttl)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("store embedding cache: %w", err)
	}
	return nil
}

// encodeVector packs a vector as little-endian float32 bytes.
func encodeVector(vector []float32) []byte {
	raw := make([]byte, 4*len(vector))
	for i, value := range vector {
		binary.LittleEndian.PutUint32(raw[4*i:], math.Float32bits(value))
	}
	return raw
}

// decodeVector reverses encodeVector.
func decodeVector(raw string) ([]float32, error) {
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil, errors.New("cached vector has an invalid length")
	}
	vector := make([]float32, len(raw)/4)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32([]byte(raw[4*i : 4*i+4])))
	}
	return vector, nil
}

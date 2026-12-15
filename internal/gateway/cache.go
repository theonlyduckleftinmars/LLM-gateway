package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
)

// cacheTarget is the Target of an attempt answered from the cache.
const cacheTarget = config.ReservedID

// CacheKey is the hex sha256 of feature, the model count, each target model, system, user and
// decimal max_tokens, each written as "<len>:<bytes>" so fields cannot run together.
func CacheKey(feature string, models []string, system, user string, maxTokens int) string {
	h := sha256.New()
	fields := append([]string{feature, strconv.Itoa(len(models))}, models...)
	for _, f := range append(fields, system, user, strconv.Itoa(maxTokens)) {
		h.Write([]byte(strconv.Itoa(len(f)) + ":" + f))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (g *Gateway) cacheKey(f config.Feature, a Ask) string {
	if f.CacheDays <= 0 {
		return ""
	}
	models := make([]string, len(f.Targets))
	for i, id := range f.Targets {
		models[i] = g.cfg.Targets[id].Model
	}
	return CacheKey(f.ID, models, a.System, a.User, a.MaxTokens)
}

// cacheHit answers from the cache. A retry (any Exclude) and an off cache never read it.
func (g *Gateway) cacheHit(ctx context.Context, a Ask, key string) (Answer, bool, error) {
	if key == "" || len(a.Exclude) > 0 {
		return Answer{}, false, nil
	}
	text, ok, err := g.st.CacheGet(ctx, key)
	if err != nil {
		return Answer{}, false, g.storeErr(ctx)
	}
	if !ok {
		return Answer{}, false, nil
	}
	id, err := newID()
	if err != nil {
		return Answer{}, false, ErrStore
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	rec := store.Attempt{Feature: a.Feature, Target: cacheTarget, CacheKey: key, Text: text, Cached: true}
	if err := g.st.SaveAttempt(wctx, id, rec); err != nil {
		return Answer{}, false, g.storeErr(ctx)
	}
	return Answer{Text: text, AttemptID: id, Target: cacheTarget, Cached: true}, true, nil
}

// applyCache updates the cache from a verdict: an ok on a fresh answer stores it, and any
// other code (known or not) on a cached answer evicts it. A store error is returned, never swallowed.
func (g *Gateway) applyCache(ctx context.Context, f config.Feature, at store.Attempt, verdict string) error {
	switch {
	case at.CacheKey == "":
		return nil
	case !at.Cached && verdict == "ok" && f.CacheDays > 0:
		return g.st.CachePut(ctx, at.CacheKey, at.Text, time.Duration(f.CacheDays)*24*time.Hour)
	case at.Cached && verdict != "ok":
		return g.st.CacheDelete(ctx, at.CacheKey)
	}
	return nil
}

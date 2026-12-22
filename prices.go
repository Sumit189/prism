package main

// Prices: what an API run costs, estimated from its tokens. These are list prices in US dollars per million tokens,
// copied from the providers' pricing pages (Anthropic and OpenAI, 2026-12); they are estimates, not a bill: discounts,
// batch, regional and long-context pricing are not modelled. An admin can add or correct models in
// <data dir>/prices.json, {"model-id": {"in": 2, "out": 10, "cache_read": 0.2, "cache_write": 2.5}}, read when it
// changes and kept in the database (restored from there when the file is lost). Ollama runs cost nothing. A model in neither table costs the dearest built-in price on Anthropic's or
// OpenAI's own API (so budgets still hold), and 0 elsewhere (an OpenAI-compatible server, LiteLLM), counted in tokens.
// The Claude Code provider doesn't use this table: the CLI reports its own estimate.

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Price is dollars per million tokens. CacheRead and CacheWrite default from In when zero (a tenth, and 1.25x).
type Price struct {
	In         float64 `json:"in"`
	Out        float64 `json:"out"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

var builtinPrices = map[string]Price{
	// Anthropic
	"claude-fable-5-2":  {In: 8, Out: 40, CacheRead: 0.2, CacheWrite: 10},
	"claude-fable-5-1":  {In: 10, Out: 50, CacheRead: 1, CacheWrite: 12.5},
	"claude-fable-5":    {In: 10, Out: 50, CacheRead: 1, CacheWrite: 12.5},
	"claude-opus-5-5":   {In: 4, Out: 20, CacheRead: 0.2, CacheWrite: 5},
	"claude-opus-5":     {In: 5, Out: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-8":   {In: 5, Out: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-7":   {In: 5, Out: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-opus-4-6":   {In: 5, Out: 25, CacheRead: 0.5, CacheWrite: 6.25},
	"claude-sonnet-5-5": {In: 2, Out: 10, CacheRead: 0.1, CacheWrite: 2.5},
	"claude-sonnet-5":   {In: 2, Out: 10, CacheRead: 0.2, CacheWrite: 2.5},
	"claude-sonnet-4-6": {In: 3, Out: 15, CacheRead: 0.3, CacheWrite: 3.75},
	"claude-haiku-5-5":  {In: 0.1, Out: 0.5, CacheRead: 0.01, CacheWrite: 0.125},
	"claude-haiku-4-5":  {In: 1, Out: 5, CacheRead: 0.1, CacheWrite: 1.25},
	// OpenAI (standard tier, short context); CacheWrite is not billed separately
	"gpt-6.2-astra": {In: 8, Out: 40, CacheRead: 0.4, CacheWrite: 8},
	"gpt-6.2-sol":   {In: 2, Out: 10, CacheRead: 0.1, CacheWrite: 2},
	"gpt-6-astra":   {In: 10, Out: 50, CacheRead: 1, CacheWrite: 10},
	"gpt-6.1-sol":   {In: 2, Out: 10, CacheRead: 0.1, CacheWrite: 2},
	"gpt-6.1-terra": {In: 1, Out: 5, CacheRead: 0.05, CacheWrite: 1},
	"gpt-6-luna":    {In: 0.1, Out: 0.5, CacheRead: 0.01, CacheWrite: 0.1},
	"gpt-6-sol":     {In: 2, Out: 10, CacheRead: 0.2, CacheWrite: 2},
	"gpt-5.6-sol":   {In: 5, Out: 30, CacheRead: 0.5, CacheWrite: 5},
	"gpt-5.6-terra": {In: 2, Out: 12, CacheRead: 0.2, CacheWrite: 2},
	"gpt-5.6-luna":  {In: 0.2, Out: 1.2, CacheRead: 0.02, CacheWrite: 0.2},
	"gpt-5.5":       {In: 5, Out: 30, CacheRead: 0.5, CacheWrite: 5},
	"gpt-5.4":       {In: 2.5, Out: 15, CacheRead: 0.25, CacheWrite: 2.5},
	"gpt-5.4-mini":  {In: 0.75, Out: 4.5, CacheRead: 0.075, CacheWrite: 0.75},
	"gpt-5.4-nano":  {In: 0.2, Out: 1.25, CacheRead: 0.02, CacheWrite: 0.2},
	"gpt-5.2":       {In: 1.75, Out: 14, CacheRead: 0.175, CacheWrite: 1.75},
	"gpt-5.1":       {In: 1.25, Out: 10, CacheRead: 0.125, CacheWrite: 1.25},
	"gpt-4.1":       {In: 2, Out: 8, CacheRead: 0.5, CacheWrite: 2},
	"gpt-4.1-mini":  {In: 0.4, Out: 1.6, CacheRead: 0.1, CacheWrite: 0.4},
	"gpt-4o":        {In: 2.5, Out: 10, CacheRead: 1.25, CacheWrite: 2.5},
	"gpt-4o-mini":   {In: 0.15, Out: 0.6, CacheRead: 0.075, CacheWrite: 0.15},
}

// priceFile is the admin's overrides, reloaded when the file changes.
var priceFile struct {
	sync.Mutex
	mod    time.Time
	prices map[string]Price
}

func pricesPath() string { return filepath.Join(dataDir(), "prices.json") }

func overridePrices() map[string]Price {
	priceFile.Lock()
	defer priceFile.Unlock()
	fi, err := os.Stat(pricesPath())
	if err != nil {
		priceFile.prices, priceFile.mod = nil, time.Time{}
		return nil
	}
	if fi.ModTime().Equal(priceFile.mod) {
		return priceFile.prices
	}
	priceFile.mod = fi.ModTime()
	b := readAdminFile("prices.json") // and kept in the database: a lost disk doesn't lose the overrides (storage.go)
	var m map[string]Price
	if len(bytes.TrimSpace(b)) == 0 { // emptied: no overrides
		priceFile.prices = nil
		return nil
	}
	if err := json.Unmarshal(b, &m); err != nil {
		log.Printf("prices.json: %v (using the built-in prices)", err)
		m = nil
	}
	priceFile.prices = m
	return m
}

// priceOf finds a model's price: the override file, then the built-in table, by exact id, then by the longest
// known id the model's id starts with or ends with (a dated snapshot "gpt-5.4-2026-03-17", OpenRouter's
// "anthropic/claude-opus-5-5", a Bedrock-style prefix).
func priceOf(model string) (Price, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, table := range []map[string]Price{overridePrices(), builtinPrices} {
		if p, ok := table[m]; ok {
			return p, true
		}
		keys := make([]string, 0, len(table))
		for k := range table {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
		for _, k := range keys {
			if strings.HasPrefix(m, k+"-") || strings.HasSuffix(m, "/"+k) || strings.HasSuffix(m, "."+k) {
				return table[k], true
			}
		}
	}
	return Price{}, false
}

// unknownPrice prices a model of a paid API that is in neither table (a model newer than the table): the dearest
// built-in price, so the monthly and per-run budgets still stop it, rather than counting it free.
var unknownPrice = Price{In: 10, Out: 50, CacheRead: 1, CacheWrite: 12.5}

// paidAPI: the provider is Anthropic's API or OpenAI's own (not an OpenAI-compatible server at another base URL, which
// may be a local model).
func paidAPI(provider string) bool {
	switch provider {
	case provAnthropic:
		return true
	case provOpenAI:
		return strings.HasPrefix(openAIBaseURL(), "https://api.openai.com/")
	}
	return false
}

// estimateCost is a run's cost in dollars from its tokens; 0 for Ollama, and for a model in neither table on any other
// server (an OpenAI-compatible base URL, a LiteLLM proxy that didn't say). A model in neither table on Anthropic's or
// OpenAI's own API costs unknownPrice.
func estimateCost(provider, model string, u tokenUsage) float64 {
	if provider == provOllama {
		return 0
	}
	p, ok := priceOf(model)
	if !ok && !paidAPI(provider) {
		return 0
	}
	if !ok {
		p = unknownPrice
	}
	cr, cw := p.CacheRead, p.CacheWrite
	if cr == 0 {
		cr = p.In / 10
	}
	if cw == 0 {
		cw = p.In * 1.25
	}
	return (float64(u.In)*p.In + float64(u.Out)*p.Out + float64(u.CacheRead)*cr + float64(u.CacheWrite)*cw) / 1e6
}

// Package scanner periodically scores sentiment for watchlist subjects so
// the agent and widgets have a sentiment history to compare against.
package scanner

import (
	"context"
	"log/slog"
	"time"

	"github.com/Yanuk-K/miradesk/internal/research"
	"github.com/Yanuk-K/miradesk/internal/store"
)

type Scanner struct {
	Store    *store.Store
	Research *research.Hub
	Scorer   *research.Scorer
	Every    time.Duration
}

func (s *Scanner) Run(ctx context.Context) {
	if s.Every <= 0 {
		return
	}
	t := time.NewTimer(30 * time.Second) // let the server settle first
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.ScanOnce(ctx)
		t.Reset(s.Every)
	}
}

func (s *Scanner) ScanOnce(ctx context.Context) {
	ws, err := s.Store.Watchlist(ctx)
	if err != nil || len(ws) == 0 {
		return
	}
	for _, w := range ws {
		if ctx.Err() != nil {
			return
		}
		start := time.Now()
		c, cancel := context.WithTimeout(ctx, 3*time.Minute)
		news, _ := s.Research.News(c, w.Subject, research.NewsOptions{Days: 1, Limit: 40, Crypto: w.Crypto})
		soc, _ := s.Research.Social(c, w.Subject, research.SocialOptions{Days: 1, Limit: 60, Symbol: w.Symbol})
		items := research.Dedupe(append(news, soc...))
		if len(items) == 0 {
			cancel()
			continue
		}
		method, _ := s.Scorer.Score(c, w.Subject, items)
		sum := research.Summarize(w.Subject, method, items, 6*time.Hour)
		err := s.Store.SaveSentiment(c, store.SentimentPoint{Subject: w.Subject, Time: time.Now(), Score: sum.Score, NewsScore: sum.NewsScore,
			SocialScore: sum.SocialScore, N: sum.Relevant, Bullish: sum.Bullish, Bearish: sum.Bearish, Method: method}, sum)
		cancel()
		slog.Info("watchlist sentiment", "subject", w.Subject, "score", sum.Score, "items", sum.Relevant, "err", err, "dur", time.Since(start).Round(time.Millisecond))
	}
}

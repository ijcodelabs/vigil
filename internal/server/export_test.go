package server

import (
	"context"
	"time"

	"github.com/ijcodelabs/vigil/internal/alerting"
)

// Hooks for the tests in package server_test.

func (s *Server) SendAlerts(ctx context.Context, alerts []alerting.Alert) error {
	return s.am.Send(ctx, alerts)
}

func (s *Server) SyncIncidents(ctx context.Context, now time.Time) { s.syncIncidents(ctx, now) }

func (s *Server) PageOnce(ctx context.Context, now time.Time) error { return s.pageOnce(ctx, now) }

func (s *Server) SetTelegramAPI(url string) { s.telegramAPI = url }

func (s *Server) AskEscalation(incidentKey, by string, at time.Time) error {
	return s.store.RequestEscalation(incidentKey, by, at)
}

// SetTailTiming shortens the live tail's keep-alive and lifetime.
func SetTailTiming(keepAlive, life time.Duration) { tailKeepAlive, tailMaxLife = keepAlive, life }
func (s *Server) StatusNewsOnce(ctx context.Context, now time.Time) error {
	return s.statusNewsOnce(ctx, now)
}

func (s *Server) DeliverStatusMail(ctx context.Context, now time.Time) { s.deliverStatusMail(ctx, now) }
func (s *Server) RefreshContacts(ctx context.Context)                  { s.refreshContacts(ctx) }
func (s *Server) SendDueReports(ctx context.Context, now time.Time)    { s.sendDueReports(ctx, now) }

// ExpireShare ends a share link now, as its expiry would.
func (s *Server) ExpireShare(id int64) error {
	_, err := s.store.db.Exec(`UPDATE dashboard_shares SET expires = ? WHERE id = ?`, time.Now().Unix(), id)
	return err
}

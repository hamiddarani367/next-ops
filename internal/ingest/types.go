package ingest

import "time"

type Alert struct {
	Fingerprint string
	Status      string
	Alertname   string
	Severity    string
	Labels      map[string]string
	Annotations map[string]string
	StartsAt    time.Time
	EndsAt      time.Time
	GroupKey    string   // ← جدید، برای رندر در burst prompt
}

type Group struct {
	Key    string
	Alerts []Alert
	Mode   string   // "normal" | "burst"   ← جدید
}

type Payload struct {
	GroupKey string
	Alerts   []Alert
}
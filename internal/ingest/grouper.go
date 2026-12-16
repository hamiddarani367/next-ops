package ingest

import (
	"fmt"
	"sort"
)

// GroupBy organizes firing alerts into investigation groups.
//
// Strategy:
//   1. If Alertmanager provided a groupKey, use it — it already grouped.
//   2. Otherwise, cluster by (domain, env, namespace, alertname).
//   3. If any cluster has more than maxPerGroup alerts, split it.
func GroupBy(alerts []Alert, groupKey string, maxPerGroup int) []Group {
	if len(alerts) == 0 {
		return nil
	}
	if maxPerGroup <= 0 {
		maxPerGroup = 20
	}

	if groupKey != "" {
		// Alertmanager already grouped them.
		return []Group{{Key: groupKey, Alerts: alerts}}
	}

	// Fallback: cluster ourselves.
	clusters := make(map[string][]Alert)
	for _, a := range alerts {
		key := clusterKey(a)
		clusters[key] = append(clusters[key], a)
	}

	var out []Group
	for key, groupAlerts := range clusters {
		if len(groupAlerts) <= maxPerGroup {
			out = append(out, Group{Key: key, Alerts: groupAlerts})
			continue
		}
		// Split oversized clusters.
		sort.Slice(groupAlerts, func(i, j int) bool {
			return groupAlerts[i].StartsAt.Before(groupAlerts[j].StartsAt)
		})
		for i := 0; i < len(groupAlerts); i += maxPerGroup {
			end := i + maxPerGroup
			if end > len(groupAlerts) {
				end = len(groupAlerts)
			}
			out = append(out, Group{
				Key:    fmt.Sprintf("%s#%d", key, i/maxPerGroup),
				Alerts: groupAlerts[i:end],
			})
		}
	}
	return out
}

func clusterKey(a Alert) string {
	return fmt.Sprintf("%s/%s/%s/%s",
		a.Labels["domain"],
		a.Labels["env"],
		a.Labels["namespace"],
		a.Alertname,
	)
}
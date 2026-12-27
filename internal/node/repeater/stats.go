package repeater

import (
	"bytes"
	"encoding/hex"
	"sort"
	"time"
)

// Stats is a live snapshot of the repeater's relay activity, for the API.
type Stats struct {
	Name             string   `json:"name"`
	PubKey           string   `json:"pubkey"`
	UptimeSecs       int64    `json:"uptimeSecs"`
	PacketsReceived  uint64   `json:"packetsReceived"`
	PacketsForwarded uint64   `json:"packetsForwarded"`
	TxQueueLen       int      `json:"txQueueLen"`
	Neighbors        int      `json:"neighbors"`
	Latitude         float64  `json:"latitude"`
	Longitude        float64  `json:"longitude"`
	LastSNR          *float64 `json:"lastSnr"`    // dB
	LastRSSI         *int     `json:"lastRssi"`   // dBm
	NoiseFloor       *int     `json:"noiseFloor"` // dBm
	BatteryMV        *int     `json:"batteryMv"`
	RxAirSecs        uint64   `json:"rxAirSecs"`
	TxAirSecs        uint64   `json:"txAirSecs"`
	FloodTx          uint64   `json:"floodTx"`
	DirectTx         uint64   `json:"directTx"`
	FloodRx          uint64   `json:"floodRx"`
	DirectRx         uint64   `json:"directRx"`
	FloodDups        uint64   `json:"floodDups"`
	DirectDups       uint64   `json:"directDups"`
	BackupRelays     *uint64  `json:"backupRelays,omitempty"` // only with a dedupe peer set
}

// NeighborInfo is a directly-heard repeater, for the API neighbours list.
type NeighborInfo struct {
	PubKey  string  `json:"pubkey"`
	Name    string  `json:"name"`
	SNR     float64 `json:"snr"`
	SecsAgo int64   `json:"secsAgo"`
}

func (r *Repeater) Stats() Stats {
	r.neighbors.Lock()
	nCount := len(r.neighbors.m)
	r.neighbors.Unlock()

	cfg, c := r.cfgSnapshot(), r.Counters()
	s := Stats{
		Name:             cfg.Name,
		PubKey:           hex.EncodeToString(r.Node().Identity().PublicKeyBytes()),
		UptimeSecs:       c.UptimeSecs,
		PacketsReceived:  c.Received,
		PacketsForwarded: r.fwdCount.Load(),
		TxQueueLen:       r.Node().TxQueueLen(),
		Neighbors:        nCount,
		LastSNR:          c.LastSNR,
		LastRSSI:         c.LastRSSI,
		NoiseFloor:       c.NoiseFloor,
		BatteryMV:        c.BatteryMV,
		RxAirSecs:        c.RxAirSecs,
		TxAirSecs:        c.TxAirSecs,
		FloodTx:          c.SentFlood,
		DirectTx:         c.SentDirect,
		FloodRx:          c.Route.FloodReceived,
		DirectRx:         c.Route.DirectReceived,
		FloodDups:        c.Route.FloodDuplicates,
		DirectDups:       c.Route.DirectDuplicates,
	}
	if r.hasDedupe {
		n := r.backupRelays.Load()
		s.BackupRelays = &n
	}
	if cfg.Latitude != nil {
		s.Latitude = *cfg.Latitude
	}
	if cfg.Longitude != nil {
		s.Longitude = *cfg.Longitude
	}
	return s
}

// snapshotNeighbors copies the directly-heard neighbours under the lock, newest first; callers only format.
func (r *Repeater) snapshotNeighbors() []neighbor {
	r.neighbors.Lock()
	out := make([]neighbor, 0, len(r.neighbors.m))
	for _, n := range r.neighbors.m {
		out = append(out, *n)
	}
	r.neighbors.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].heard.After(out[j].heard) })
	return out
}

// Neighbors returns the directly-heard repeaters, newest first.
func (r *Repeater) Neighbors() []NeighborInfo {
	now := time.Now()
	list := r.snapshotNeighbors()
	out := make([]NeighborInfo, len(list))
	for i, n := range list {
		out[i] = NeighborInfo{
			PubKey:  hex.EncodeToString(n.pubkey[:]),
			Name:    n.name,
			SNR:     n.snr,
			SecsAgo: int64(now.Sub(n.heard).Seconds()),
		}
	}
	return out
}

// maxNeighbors is far past the firmware's 50, but keeps forged adverts from growing the table without end.
const maxNeighbors = 256

// putNeighbor stores a neighbour, making room as the firmware does by dropping the one heard longest ago; the caller holds the lock.
func (r *Repeater) putNeighbor(n *neighbor) {
	if _, known := r.neighbors.m[n.pubkey]; !known && len(r.neighbors.m) >= maxNeighbors {
		var oldest *neighbor
		for _, x := range r.neighbors.m {
			if oldest == nil || x.heard.Before(oldest.heard) {
				oldest = x
			}
		}
		delete(r.neighbors.m, oldest.pubkey)
	}
	r.neighbors.m[n.pubkey] = n
}

// removeNeighbor drops every neighbour whose key starts with the prefix, as firmware `neighbor.remove` does.
func (r *Repeater) removeNeighbor(prefix []byte) {
	r.neighbors.Lock()
	defer r.neighbors.Unlock()
	for k := range r.neighbors.m {
		if bytes.HasPrefix(k[:], prefix) {
			delete(r.neighbors.m, k)
		}
	}
}

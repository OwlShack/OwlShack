package repeater

import (
	"context"
	"encoding/hex"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/meshpath"
	"github.com/OwlShack/OwlShack/internal/store"
)

func (r *Repeater) registerHandlers() {
	r.Node().OnPacket(meshcore.PayloadTypeAdvert, r.handleAdvert)
	r.Node().OnPacket(meshcore.PayloadTypeControl, r.handleControl) // discover req/resp
}

// handleAdvert also persists peers so a repeater-only deployment populates discovered_peers; Upsert makes the overlap with a companion harmless.
func (r *Repeater) handleAdvert(pkt *meshcore.Packet) {
	adv, err := meshcore.AdvertFromBytes(pkt.Payload)
	if err != nil || !adv.Verify() {
		return
	}
	appData := adv.AppData()

	// Firmware onAdvertRecv: a zero-hop REPEATER advert is a direct RF neighbour, unless it is a "Share" (transport codes {0,0}).
	isShare := pkt.IsTransport() && pkt.TransportCode1 == 0 && pkt.TransportCode2 == 0
	if pkt.PathHashCount() == 0 && !isShare && appData.Type == "REPEATER" {
		pub := adv.PublicKey.PublicKey()
		if pub != r.Node().Identity().Identity.PublicKey() { // don't record ourselves
			snr := 0.0
			if pkt.HasSignalInfo {
				snr = float64(pkt.SNR)
			}
			r.neighbors.Lock()
			r.neighbors.m[pub] = &neighbor{pubkey: pub, name: appData.Name, snr: snr, heard: time.Now()}
			r.neighbors.Unlock()
			if r.hub != nil {
				r.hub.Broadcast("repeaterNeighbors", NeighborInfo{
					PubKey: hex.EncodeToString(pub[:]),
					Name:   appData.Name,
					SNR:    snr,
				})
			}
		}
	}

	if appData.Name == "" { // invalid or nameless app data: a neighbour at most, never a peer (firmware onAdvertRecv)
		return
	}
	p := &store.Peer{
		PubKey:          adv.PublicKey.PublicKeyBytes(),
		Name:            appData.Name,
		Type:            appData.Type,
		Lat:             appData.Lat,
		Lon:             appData.Lon,
		Feat1:           appData.Feat1,
		Feat2:           appData.Feat2,
		OutPath:         pkt.Path,
		OutPathHashSize: meshpath.AdvertHashSize(pkt),
		LastAdvertTS:    adv.Timestamp,
		LastSeen:        time.Now(),
	}
	if pkt.HasSignalInfo {
		snr := float64(pkt.SNR)
		p.SNR = &snr
		p.RSSI = &pkt.RSSI
	}

	r.store.WriteAsync(func() {
		if err := r.store.Peers.Upsert(context.Background(), p); err != nil {
			r.log.Error("failed to persist peer", "error", err)
			return
		}
		if r.hub != nil {
			r.hub.Broadcast("peers", map[string]any{
				"pubkey":          hex.EncodeToString(p.PubKey[:]),
				"name":            p.Name,
				"type":            p.Type,
				"lat":             p.Lat,
				"lon":             p.Lon,
				"snr":             p.SNR,
				"rssi":            p.RSSI,
				"outPath":         hex.EncodeToString(p.OutPath),
				"outPathHashSize": p.OutPathHashSize,
				"lastAdvertTs":    p.LastAdvertTS,
				"lastSeen":        p.LastSeen.Format(time.RFC3339),
			})
		}
	})
}

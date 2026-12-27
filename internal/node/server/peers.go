package server

import (
	"context"
	"encoding/hex"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/api"
	"github.com/OwlShack/OwlShack/internal/meshpath"
	"github.com/OwlShack/OwlShack/internal/store"
)

// RecordPeer stores the sender of a verified advert, so an install with no companion still knows the nodes around it; the upsert makes the overlap with one harmless.
func (s *Server) RecordPeer(pkt *meshcore.Packet, adv *meshcore.Advert, hub *api.Hub) {
	appData := adv.AppData()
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

	st := s.opts.Store
	st.WriteAsync(func() {
		if err := st.Peers.Upsert(context.Background(), p); err != nil {
			s.log.Error("failed to persist peer", "error", err)
			return
		}
		if hub != nil {
			hub.Broadcast("peers", map[string]any{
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

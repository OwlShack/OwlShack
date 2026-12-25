package repeater

import (
	"encoding/hex"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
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

	// Firmware onAdvertRecv: a zero-hop REPEATER advert is a direct RF neighbour, unless it is a "Share" (transport codes {0,0}) or was sent by another of our own nodes.
	isShare := pkt.IsTransport() && pkt.TransportCode1 == 0 && pkt.TransportCode2 == 0
	if pkt.PathHashCount() == 0 && !isShare && !pkt.IsLocal() && appData.Type == "REPEATER" {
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

	r.RecordPeer(pkt, adv, r.hub)
}

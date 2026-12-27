package server

import (
	"math"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"
	"github.com/OwlShack/meshcore-go/node"
)

// errBadText is the firmware's ERR_EVENT bit for a text that is not valid UTF-8 or badly padded.
const errBadText = 1 << 8

func (s *Server) countRx(data []byte, snr float32, rssi int8, hasSignal bool) {
	s.recvCount.Add(1)
	if hasSignal {
		s.lastRSSI.Store(int32(rssi))
		s.lastSNRx4.Store(int32(snr * 4)) // firmware (int16_t)(getLastSNR()*4): truncated quarter-dB
		s.haveSignal.Store(true)
	}
	if s.airtime != nil {
		s.rxAirtimeMs.Add(uint64(s.airtime(len(data))))
	}
	if s.logging.Load() {
		s.log.Info("pkt rx", "len", len(data), "snr", snr, "rssi", rssi)
	}
}

// CountTx mirrors the firmware Dispatcher: our own adverts and replies count, not just relays.
func (s *Server) CountTx(flood bool) {
	if flood {
		s.sentFlood.Add(1)
		return
	}
	s.sentDirect.Add(1)
}

// CountTxAirtime adds a packet's wire size, header and path length byte included.
func (s *Server) CountTxAirtime(pkt *meshcore.Packet) {
	if s.airtime != nil {
		s.txAirtimeMs.Add(uint64(s.airtime(2 + len(pkt.Path) + len(pkt.Payload))))
	}
}

// EstAirtime is the radio's estimate in ms for a packet this long; false while its params are unknown.
func (s *Server) EstAirtime(packetLen int) (uint32, bool) {
	if s.airtime == nil {
		return 0, false
	}
	return s.airtime(packetLen), true
}

// Counters is a live snapshot of the node's traffic and board, for the API.
type Counters struct {
	UptimeSecs int64
	Received   uint64
	SentFlood  uint64
	SentDirect uint64
	Route      node.RouteStats // since the last `clear stats`
	RxAirSecs  uint64
	TxAirSecs  uint64
	LastSNR    *float64 // dB, nil before anything is heard
	LastRSSI   *int     // dBm
	NoiseFloor *int     // dBm, nil when unmeasured
	BatteryMV  *int     // nil on a host with no cell
}

func (s *Server) Counters() Counters {
	c := Counters{
		UptimeSecs: int64(s.uptime().Seconds()),
		Received:   s.recvCount.Load(),
		SentFlood:  s.sentFlood.Load(),
		SentDirect: s.sentDirect.Load(),
		Route:      s.routeCounters(),
		RxAirSecs:  s.rxAirtimeMs.Load() / 1000,
		TxAirSecs:  s.txAirtimeMs.Load() / 1000,
	}
	if s.haveSignal.Load() {
		snr := float64(s.lastSNRx4.Load()) / 4
		rssi := int(s.lastRSSI.Load())
		c.LastSNR, c.LastRSSI = &snr, &rssi
	}
	ds := s.deviceStats()
	if ds.HaveNoiseFloor {
		nf := int(ds.NoiseFloor)
		c.NoiseFloor = &nf
	}
	if ds.HaveBattery {
		mv := int(ds.BatteryMV)
		c.BatteryMV = &mv
	}
	return c
}

func (s *Server) uptime() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.startedAt.IsZero() {
		return 0
	}
	return time.Since(s.startedAt)
}

// CommonStats is the part of a STATUS reply every server shares, with 0 for what has no reading.
func (s *Server) CommonStats() meshcore.CommonStats {
	c := s.Counters()
	out := meshcore.CommonStats{
		UpTimeSecs:  uint32(c.UptimeSecs),
		PacketsRecv: uint32(c.Received),
		PacketsSent: uint32(c.SentFlood + c.SentDirect), // radio getPacketsSent: every TX
		AirTimeSecs: uint32(c.TxAirSecs),
		SentFlood:   uint32(c.SentFlood),
		SentDirect:  uint32(c.SentDirect),
		RecvFlood:   uint32(c.Route.FloodReceived),
		RecvDirect:  uint32(c.Route.DirectReceived),
		DirectDups:  saturate16(c.Route.DirectDuplicates),
		FloodDups:   saturate16(c.Route.FloodDuplicates),
		ErrEvents:   uint16(s.errFlags.Load()),
	}
	if c.BatteryMV != nil {
		out.BattMilliVolts = uint16(*c.BatteryMV)
	}
	if c.NoiseFloor != nil {
		out.NoiseFloor = int16(*c.NoiseFloor)
	}
	if c.LastSNR != nil {
		out.LastRSSI, out.LastSNR = int16(*c.LastRSSI), int16(s.lastSNRx4.Load())
	}
	if s.node != nil {
		out.TxQueueLen = uint16(s.node.TxQueueLen())
	}
	return out
}

func saturate16(n uint64) uint16 { return uint16(min(n, math.MaxUint16)) }

// routeCounters returns the router's RX / dup counters since the last `clear stats`.
func (s *Server) routeCounters() node.RouteStats {
	if s.routeStats == nil {
		return node.RouteStats{}
	}
	s.mu.Lock()
	b := s.statsBase // read first, so a `clear stats` meanwhile can't leave it ahead of r
	s.mu.Unlock()
	r := s.routeStats()
	r.FloodReceived -= b.FloodReceived
	r.DirectReceived -= b.DirectReceived
	r.FloodDuplicates -= b.FloodDuplicates
	r.DirectDuplicates -= b.DirectDuplicates
	r.FloodRelays -= b.FloodRelays
	r.DirectRelays -= b.DirectRelays
	r.Delivered -= b.Delivered
	return r
}

// ClearStats resets what the firmware's `clear stats` does: recv/sent, route and dup counters, but not airtime or the last signal.
func (s *Server) ClearStats() {
	s.recvCount.Store(0)
	s.sentFlood.Store(0)
	s.sentDirect.Store(0)
	s.errFlags.Store(0)
	if s.routeStats != nil {
		base := s.routeStats()
		s.mu.Lock()
		s.statsBase = base
		s.mu.Unlock()
	}
	if s.opts.ClearStats != nil {
		s.opts.ClearStats()
	}
}

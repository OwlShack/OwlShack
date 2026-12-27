package repeater

import (
	"sort"
	"time"

	meshcore "github.com/OwlShack/meshcore-go"

	"github.com/OwlShack/OwlShack/internal/node/server"
)

// Matches the firmware's results_buffer so a neighbours reply still fits one packet.
const neighboursMaxBody = 130

// handleAnonSubReq replies [sender_ts:4][now:4][body] along the caller-supplied return path; firmware answers these on direct requests only.
func (r *Repeater) handleAnonSubReq(req server.AnonRequest) {
	if req.Packet.IsRouteFlood() || !r.anonLimiter.Allow() {
		return
	}
	subType, path, hashSize, err := meshcore.ParseAnonRequest(req.Body)
	if err != nil {
		return
	}

	cfg := r.cfgSnapshot()
	now := uint32(time.Now().Unix())
	var reply []byte
	switch subType {
	case meshcore.AnonReqTypeRegions:
		reply = meshcore.BuildAnonRegionsReply(meshcore.AnonRegionsReply{Clock: now, Regions: server.FloodRegionNames(cfg.Regions, false)})
	case meshcore.AnonReqTypeOwner:
		reply = meshcore.BuildAnonOwnerReply(meshcore.AnonOwnerReply{Clock: now, Name: cfg.Name, Owner: cfg.OwnerInfo})
	case meshcore.AnonReqTypeBasic:
		var feat byte
		if cfg.IsFwdDisabled() {
			feat |= 0x80 // "is disabled" bit; we have no bridge bits to set
		}
		reply = meshcore.BuildAnonBasicReply(meshcore.AnonBasicReply{Clock: now, Features: feat})
	default:
		return
	}
	body := meshcore.BuildTaggedPlaintext(req.Tag, reply)

	me := r.Node().Identity().PublicKey()
	payload, err := server.EncryptPayload(req.Secret, func(mac [2]byte, enc []byte) ([]byte, error) {
		return (&meshcore.Response{Destination: req.Sender[0], Source: me[0], MAC: mac, EncryptedPayload: enc}).ToBytes()
	}, body)
	if err != nil {
		return
	}
	if err := r.SendPacket(&meshcore.Packet{
		Header:     meshcore.MakeHeader(meshcore.RouteTypeDirect, meshcore.PayloadTypeResponse, 0),
		PathLength: meshcore.MakePathLen(hashSize, uint8(len(path)/int(hashSize))),
		Path:       path,
		Payload:    payload,
	}, nil, server.ReplyDelay); err != nil {
		r.log.Error("anon sub-request reply failed", "subType", subType, "error", err)
	}
}

// buildReqResponse is simple_repeater's handleRequest; false answers nothing, and only telemetry can exceed MaxBody.
func (r *Repeater) buildReqResponse(req server.Request) ([]byte, bool) {
	switch req.Body[0] {
	case meshcore.ReqTypeGetStatus:
		return r.statusBody(), true
	case meshcore.ReqTypeGetNeighbours:
		nr, err := meshcore.ParseNeighboursRequest(req.Body)
		if err != nil {
			return nil, false // short, or an unknown request version
		}
		return r.neighboursBody(nr), true
	case meshcore.ReqTypeGetOwnerInfo:
		return r.OwnerInfoBody(), true
	case meshcore.ReqTypeGetAccessList:
		return r.AccessListBody(req, func(c server.Client) bool { return c.Permissions != 0 })
	case meshcore.ReqTypeGetTelemetryData:
		return r.TelemetryBody(req), true
	case meshcore.ReqTypeSubscribe:
		return r.Subscribe(req)
	case meshcore.ReqTypeUnsubscribe:
		return r.Unsubscribe(req)
	default:
		return nil, false
	}
}

// statusBody is the repeater's RepeaterStats; untracked counters stay zero.
func (r *Repeater) statusBody() []byte {
	return meshcore.BuildRepeaterStats(meshcore.RepeaterStats{CommonStats: r.CommonStats(), RxAirTimeSecs: uint32(r.Counters().RxAirSecs)})
}

// sortNeighbours applies the firmware order_by selector: 0=newest (native order), 1=oldest, 2=strongest, 3=weakest.
func sortNeighbours(list []neighbor, orderBy byte) {
	switch orderBy {
	case 1:
		sort.Slice(list, func(i, j int) bool { return list[i].heard.Before(list[j].heard) })
	case 2:
		sort.Slice(list, func(i, j int) bool { return list[i].snr > list[j].snr })
	case 3:
		sort.Slice(list, func(i, j int) bool { return list[i].snr < list[j].snr })
	}
}

// neighboursBody pages the neighbours as the firmware does, stopping where its 130-byte results_buffer is full.
func (r *Repeater) neighboursBody(req meshcore.NeighboursRequest) []byte {
	now := time.Now()
	list := r.snapshotNeighbors()
	sortNeighbours(list, req.OrderBy)
	reply := meshcore.NeighboursReply{Total: uint16(len(list))}
	page := list[min(int(req.Offset), len(list)):]
	page = page[:min(int(req.Count), len(page), neighboursMaxBody/(int(req.PrefixLen)+5))]
	for _, n := range page {
		reply.Neighbours = append(reply.Neighbours, meshcore.Neighbour{Prefix: n.pubkey[:req.PrefixLen], HeardSecsAgo: uint32(now.Sub(n.heard).Seconds()), SNR: meshcore.SNRToWire(float32(n.snr))})
	}
	return meshcore.BuildNeighboursReply(reply)
}

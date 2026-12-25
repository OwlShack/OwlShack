package api

import (
	"encoding/json"
	"errors"
	"net/http"
)

// The settings of a modem on/off control; "modem" leaves the modem's own.
const (
	TuneModem = "modem"
	TuneOn    = "on"
	TuneOff   = "off"
)

// ModemTuning is the KISS modem's optional controls: what is stored, and what the modem runs with now.
type ModemTuning struct {
	Kiss      bool        `json:"kiss"`      // false for an SPI or openHop radio, which has none of these
	Connected bool        `json:"connected"` // false leaves every supported and current unknown
	RxBoost   ModemSwitch `json:"rxBoost"`
	FEMRxGain ModemSwitch `json:"femRxGain"`
	FEMTxGain ModemSwitch `json:"femTxGain"`
	AGCReset  AGCReset    `json:"agcReset"`
}

type ModemSwitch struct {
	Supported bool   `json:"supported"`
	Setting   string `json:"setting"` // "modem", "on" or "off"
	Current   *bool  `json:"current"` // null when unknown
}

type AGCReset struct {
	Supported   bool `json:"supported"`
	SettingSecs *int `json:"settingSecs"` // null leaves the modem's own, 0 is off
	CurrentSecs *int `json:"currentSecs"` // null when unknown
}

// ModemTuningInput sets every control; all are required, and AGCResetSecs is null to leave the modem's own.
type ModemTuningInput struct {
	RxBoost      string
	FEMRxGain    string
	FEMTxGain    string
	AGCResetSecs *int
}

func (in *ModemTuningInput) UnmarshalJSON(b []byte) error {
	var raw struct {
		RxBoost, FEMRxGain, FEMTxGain string
		AGCResetSecs                  json.RawMessage
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if len(raw.AGCResetSecs) == 0 {
		return errors.New("agcResetSecs is required: null leaves the modem's own")
	}
	in.RxBoost, in.FEMRxGain, in.FEMTxGain = raw.RxBoost, raw.FEMRxGain, raw.FEMTxGain
	return json.Unmarshal(raw.AGCResetSecs, &in.AGCResetSecs)
}

func (s *Server) handleGetModemTuning(w http.ResponseWriter, r *http.Request) {
	b, ok := s.configBackend(w)
	if !ok {
		return
	}
	out, err := b.ModemTuning(r.Context())
	if err != nil {
		s.writeOpError(w, "modem controls", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePutModemTuning(w http.ResponseWriter, r *http.Request) {
	b, ok := s.configBackend(w)
	if !ok {
		return
	}
	var in ModemTuningInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	out, err := b.SaveModemTuning(r.Context(), in)
	if err != nil {
		s.writeOpError(w, "modem controls", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

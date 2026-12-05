package types

type HeartbeatRequest struct {
	ModuleID        string `json:"module_id"`
	FirmwareVersion string `json:"firmware_version,omitempty"`
	UptimeSeconds   uint64 `json:"uptime_s,omitempty"`
	DoorClosed      *bool  `json:"door_closed,omitempty"`
	RSSIDbm         *int   `json:"rssi_dbm,omitempty"`
	IP              string `json:"ip,omitempty"`
	FreeHeapBytes   uint32 `json:"free_heap_bytes,omitempty"`
	Sequence        uint32 `json:"sequence,omitempty"`

	// Module health. ReaderOK and StrikeOK are nil when the module does not
	// report them (no reader or strike, or older firmware).
	ReaderOK      *bool  `json:"reader_ok,omitempty"`
	StrikeOK      *bool  `json:"strike_ok,omitempty"`
	DroppedEvents uint32 `json:"dropped_events,omitempty"`

	// Challenge echoes the one the server's previous reply carried (base64
	// in JSON). See HeartbeatService.RequireChallenge.
	Challenge []byte `json:"challenge,omitempty"`
}

type HeartbeatResponse struct {
	OK         bool   `json:"ok"`
	Known      bool   `json:"known"`
	ModuleID   string `json:"module_id"`
	ServerTime string `json:"server_time"`
	// Challenge is for the module's next heartbeat; empty when the server
	// requires none.
	Challenge []byte `json:"challenge,omitempty"`
	// Recorded is false for a heartbeat that did not carry the current
	// challenge: it only got a new one and the time. Not sent to devices.
	Recorded bool `json:"-"`
}

package main

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/store"
	"google.golang.org/protobuf/proto"
)

// --full-history-pair used to replace the whole HistorySyncConfig, so the
// phone was never told the client supports call-log history and the other
// capabilities whatsmeow advertises by default.
func TestFullHistoryPairKeepsDefaultCapabilities(t *testing.T) {
	props := proto.Clone(store.DeviceProps).(*waCompanionReg.DeviceProps)
	if !props.GetHistorySyncConfig().GetSupportCallLogHistory() {
		t.Fatal("precondition: whatsmeow's defaults should advertise call-log history")
	}
	requestFullHistoryAtPair(props)

	cfg := props.GetHistorySyncConfig()
	if !props.GetRequireFullSync() || cfg.GetFullSyncDaysLimit() != 3650 ||
		cfg.GetFullSyncSizeMbLimit() != 102400 || cfg.GetStorageQuotaMb() != 102400 {
		t.Errorf("full-history request not applied: %v", props)
	}
	if !cfg.GetSupportCallLogHistory() || !cfg.GetSupportGroupHistory() || !cfg.GetInlineInitialPayloadInE2EeMsg() {
		t.Errorf("default capabilities dropped: %v", cfg)
	}
}

func TestFullHistoryPairWithoutDefaultConfig(t *testing.T) {
	props := &waCompanionReg.DeviceProps{}
	requestFullHistoryAtPair(props)
	if props.GetHistorySyncConfig().GetFullSyncDaysLimit() != 3650 {
		t.Errorf("config not created: %v", props)
	}
}

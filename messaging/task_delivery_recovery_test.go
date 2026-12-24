package messaging

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestTaskDeliveryResendDoesNotDuplicateConfirmedText(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("fixture")
	userID := h.dataUser(msg.FromUserID)
	_, finish, taskID := center.Begin(context.Background(), userID, "chat", "fixture", "{}", false, nil)
	finish(taskStatusSucceeded, nil)
	result := taskDeliveryResult{Text: "fixture result", Attachments: []string{filepath.Join(t.TempDir(), "missing.txt")}}
	if err := deliverTaskResult(context.Background(), center, client, msg.FromUserID, msg.ContextToken, "cid", userID, taskID, result, h.countOutbound); err == nil {
		t.Fatal("missing attachment should fail")
	}
	assertOutboundCounter(t, h, db, "text", 1)
	h.resendJob(context.Background(), client, msg, taskID, "cid", false)
	assertOutboundCounter(t, h, db, "text", 1)
}

func TestTaskDeliveryRecoverySkipsConfirmedAndDoesNotRepeatUncertain(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("fixture")
	userID := h.dataUser(msg.FromUserID)
	_, finish, taskID := center.Begin(context.Background(), userID, "chat", "fixture", "{}", false, nil)
	finish(taskStatusSucceeded, nil)
	result := taskDeliveryResult{
		Text:        "unattempted text",
		Attachments: []string{filepath.Join(t.TempDir(), "already-sent"), filepath.Join(t.TempDir(), "uncertain")},
		PartStates:  []string{taskPartSent, taskPartUncertain, ""},
	}
	payload, _ := json.Marshal(result)
	if ok, err := center.StartDelivery(userID, taskID, string(payload)); err != nil || !ok {
		t.Fatalf("start=%v err=%v", ok, err)
	}
	if ok, err := center.StartDelivery(userID, taskID, "{}"); err != nil || ok {
		t.Fatalf("second start=%v err=%v", ok, err)
	}
	// Recovery is a service startup operation, not a timeout-driven claim.
	center.MarkInterrupted()
	h.resendJob(context.Background(), client, msg, taskID, "cid", false)
	assertOutboundCounter(t, h, db, "text", 1)
	record, ok, err := center.Get(userID, taskID)
	if err != nil || !ok || record.DeliveryStatus != taskDeliveryFailed {
		t.Fatalf("record=%+v ok=%v err=%v", record, ok, err)
	}
	var saved taskDeliveryResult
	if err := json.Unmarshal([]byte(record.Result), &saved); err != nil || len(saved.PartStates) != 3 ||
		saved.PartStates[0] != taskPartSent || saved.PartStates[1] != taskPartUncertain || saved.PartStates[2] != taskPartSent {
		t.Fatalf("saved=%+v err=%v", saved, err)
	}
	h.resendJob(context.Background(), client, msg, taskID, "cid", false)
	assertOutboundCounter(t, h, db, "text", 1)
}

func TestTaskDeliveryLegacyRequiresExplicitConfirmation(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("fixture")
	userID := h.dataUser(msg.FromUserID)
	_, finish, taskID := center.Begin(context.Background(), userID, "chat", "fixture", "{}", false, nil)
	finish(taskStatusSucceeded, nil)
	if err := center.SetDelivery(userID, taskID, taskDeliveryFailed, `{"text":"legacy fixture"}`, "earlier failure"); err != nil {
		t.Fatal(err)
	}
	h.resendJob(context.Background(), client, msg, taskID, "cid", false)
	assertOutboundCounter(t, h, db, "text", 0)
	h.resendJob(context.Background(), client, msg, taskID, "cid", true)
	assertOutboundCounter(t, h, db, "text", 1)
	h.resendJob(context.Background(), client, msg, taskID, "cid", true)
	assertOutboundCounter(t, h, db, "text", 1)
}

func TestTaskDeliveryCorruptPayloadDoesNotLeaveClaimStuck(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("fixture")
	userID := h.dataUser(msg.FromUserID)
	_, finish, taskID := center.Begin(context.Background(), userID, "chat", "fixture", "{}", false, nil)
	finish(taskStatusSucceeded, nil)
	for _, payload := range []string{`invalid`, `{"text":"fixture","delivery_parts":[]}`, `{"text":"fixture","delivery_parts":["invalid"]}`} {
		if err := center.SetDelivery(userID, taskID, taskDeliveryFailed, payload, "earlier failure"); err != nil {
			t.Fatal(err)
		}
		h.resendJob(context.Background(), client, msg, taskID, "cid", false)
		record, ok, err := center.Get(userID, taskID)
		if err != nil || !ok || record.DeliveryStatus != taskDeliveryFailed || record.Result != payload {
			t.Fatalf("record=%+v ok=%v err=%v", record, ok, err)
		}
	}
	assertOutboundCounter(t, h, db, "text", 0)
}

func TestTaskDeliveryDoesNotSendBeforePersistingAttempt(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("fixture")
	userID := h.dataUser(msg.FromUserID)
	_, finish, taskID := center.Begin(context.Background(), userID, "chat", "fixture", "{}", false, nil)
	finish(taskStatusSucceeded, nil)
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_attempt BEFORE UPDATE ON tasks
        WHEN NEW.delivery_status='sending' AND NEW.result LIKE '%"uncertain"%'
        BEGIN SELECT RAISE(ABORT, 'fixture write failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := deliverTaskResult(context.Background(), center, client, msg.FromUserID, msg.ContextToken, "cid", userID, taskID, taskDeliveryResult{Text: "fixture"}, h.countOutbound); err == nil {
		t.Fatal("failed attempt record should stop sending")
	}
	assertOutboundCounter(t, h, db, "text", 0)
	if _, err := db.SQL().Exec(`DROP TRIGGER reject_attempt`); err != nil {
		t.Fatal(err)
	}
	// The call never reached the network, so ordinary resend is sufficient.
	h.resendJob(context.Background(), client, msg, taskID, "cid", false)
	assertOutboundCounter(t, h, db, "text", 1)
}

func TestTaskDeliveryFailedAcknowledgementWriteDoesNotReplayAfterRestart(t *testing.T) {
	h, db, center := newDeliveryHandler(t)
	client, _ := newOutboundClient(t)
	msg := plainUserMessage("fixture")
	userID := h.dataUser(msg.FromUserID)
	_, finish, taskID := center.Begin(context.Background(), userID, "chat", "fixture", "{}", false, nil)
	finish(taskStatusSucceeded, nil)
	if _, err := db.SQL().Exec(`CREATE TRIGGER reject_ack BEFORE UPDATE ON tasks
        WHEN NEW.result LIKE '%"sent"%'
        BEGIN SELECT RAISE(ABORT, 'fixture write failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := deliverTaskResult(context.Background(), center, client, msg.FromUserID, msg.ContextToken, "cid", userID, taskID, taskDeliveryResult{Text: "fixture"}, h.countOutbound); err == nil {
		t.Fatal("failed acknowledgement write must be reported")
	}
	assertOutboundCounter(t, h, db, "text", 1)
	if _, err := db.SQL().Exec(`DROP TRIGGER reject_ack`); err != nil {
		t.Fatal(err)
	}
	center.MarkInterrupted()
	h.resendJob(context.Background(), client, msg, taskID, "cid", false)
	assertOutboundCounter(t, h, db, "text", 1)
}

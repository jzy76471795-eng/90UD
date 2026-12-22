package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"time"
)

const (
	probeReceiptSize = 16
	probeFrameSize   = 66
	probeVersion     = 1
	probeChallenge   = 1
	probeReply       = 2
	probeStep        = 50 * time.Millisecond
)

type partyUDPChallenge struct {
	attempt     [16]byte
	key         [32]byte
	revision    uint64
	local, peer uint32
	ownReceipt  [probeReceiptSize]byte
}

func (p partyUDPChallenge) mac(body []byte) []byte {
	h := hmac.New(sha256.New, p.key[:])
	h.Write([]byte("90us/peer-udp-proof/v1"))
	h.Write(body)
	return h.Sum(nil)[:16]
}

func (p partyUDPChallenge) frame(kind byte, receipt [probeReceiptSize]byte) [probeFrameSize]byte {
	var b [probeFrameSize]byte
	b[0], b[1] = probeVersion, kind
	copy(b[2:18], p.attempt[:])
	binary.BigEndian.PutUint64(b[18:26], p.revision)
	binary.BigEndian.PutUint32(b[26:30], p.local)
	binary.BigEndian.PutUint32(b[30:34], p.peer)
	copy(b[34:50], receipt[:])
	copy(b[50:], p.mac(b[:50]))
	return b
}

func (p partyUDPChallenge) check(frame []byte) (byte, [probeReceiptSize]byte) {
	var receipt [probeReceiptSize]byte
	if len(frame) != probeFrameSize || frame[0] != probeVersion ||
		(frame[1] != probeChallenge && frame[1] != probeReply) ||
		!hmac.Equal(frame[2:18], p.attempt[:]) ||
		binary.BigEndian.Uint64(frame[18:26]) != p.revision ||
		binary.BigEndian.Uint32(frame[26:30]) != p.peer ||
		binary.BigEndian.Uint32(frame[30:34]) != p.local ||
		!hmac.Equal(frame[50:], p.mac(frame[:50])) {
		return 0, receipt
	}
	copy(receipt[:], frame[34:50])
	return frame[1], receipt
}

// prove runs while the control transaction is preparing both receives. It
// reports exactly one actual challenge/response, then continues replying to
// the other peer until signaling ends the proof phase. Game I/O starts only
// after prove returns and both sides have installed the subsequent revision.
func (p partyUDPChallenge) prove(ctx context.Context, conn net.Conn, ready chan<- [probeReceiptSize]byte) error {
	if p.attempt == ([16]byte{}) || p.key == ([32]byte{}) || p.ownReceipt == ([probeReceiptSize]byte{}) ||
		p.revision == 0 || p.local == 0 || p.peer == 0 || p.local == p.peer {
		return errors.New("invalid direct proof grant")
	}
	defer conn.SetReadDeadline(time.Time{})
	defer conn.SetWriteDeadline(time.Time{})
	probe := p.frame(probeChallenge, p.ownReceipt)
	var remoteReceipt [probeReceiptSize]byte
	ownConfirmed, reported := false, false
	next := time.Time{}
	for ctx.Err() == nil {
		now := time.Now()
		if !reported && !now.Before(next) {
			if err := conn.SetWriteDeadline(now.Add(probeStep)); err != nil {
				return err
			}
			if _, err := conn.Write(probe[:]); err != nil {
				return err
			}
			next = now.Add(probeStep)
		}
		var b [probeFrameSize + 1]byte
		if err := conn.SetReadDeadline(now.Add(probeStep)); err != nil {
			return err
		}
		n, err := conn.Read(b[:])
		if err != nil {
			if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				continue
			}
			return err
		}
		kind, receipt := p.check(b[:n])
		switch kind {
		case probeChallenge:
			if receipt != ([probeReceiptSize]byte{}) && receipt != p.ownReceipt {
				remoteReceipt = receipt
				reply := p.frame(probeReply, receipt)
				if err := conn.SetWriteDeadline(time.Now().Add(probeStep)); err != nil {
					return err
				}
				if _, err := conn.Write(reply[:]); err != nil {
					return err
				}
			}
		case probeReply:
			ownConfirmed = ownConfirmed || hmac.Equal(p.ownReceipt[:], receipt[:])
		}
		if !reported && ownConfirmed && remoteReceipt != ([probeReceiptSize]byte{}) {
			select {
			case ready <- remoteReceipt:
				reported = true
			case <-ctx.Done():
			}
		}
	}
	return ctx.Err()
}

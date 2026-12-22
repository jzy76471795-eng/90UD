package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"

	ordered "90us.local/ordered-reliable"
	"github.com/gorilla/websocket"
)

const orderedReceiptLength = 29

type wssOrderedReliable struct {
	conn               *websocket.Conn
	tx                 ordered.Sender
	rx                 ordered.Receiver
	sendKey, peerKey   []byte
	receiveDisabled    bool
	packetDeflate      bool
	referenceDeflate   bool
	packedRefSent      atomic.Uint64
	packedRefReceived  atomic.Uint64
	packedRefSaved     atomic.Uint64
	packedSent         atomic.Uint64
	packedReceived     atomic.Uint64
	packetBytesSaved   atomic.Uint64
	pendingReceipts    chan uint64
	resetWake          chan struct{}
	resetID            atomic.Uint64
	done               chan struct{}
	stopOnce           sync.Once
	referencesSent     atomic.Uint64
	referencesReceived atomic.Uint64
	rlv2Saved          atomic.Uint64
	receiptsSent       atomic.Uint64
	receiptRate        Rate
}

func newWSSOrderedReliable(conn *websocket.Conn, secret []byte, server bool) *wssOrderedReliable {
	up := derive(secret, "product/wss-ordered-receipts/up")
	down := derive(secret, "product/wss-ordered-receipts/down")
	w := &wssOrderedReliable{conn: conn, sendKey: down, peerKey: up,
		pendingReceipts: make(chan uint64, 32), resetWake: make(chan struct{}, 1), done: make(chan struct{})}
	if server {
		w.sendKey, w.peerKey = up, down
	}
	conn.SetPongHandler(w.receiveReceipt)
	go w.writeReceipts()
	return w
}

func orderedRoute(h Header) ordered.Route {
	return ordered.Route{Source: h.Source, Target: h.Target, Scope: h.Scope, Epoch: h.Epoch, Revision: h.PairRevision}
}

func (w *wssOrderedReliable) encode(codec *Codec, h Header, original []byte) ([][]byte, error) {
	route := orderedRoute(h)
	payload, mode := w.tx.Encode(route, original)
	if mode == ordered.Reference {
		plain := len(payload)
		if w.packetDeflate && w.referenceDeflate && h.PairRevision != 0 {
			if data := packWSSReference(payload); data != nil {
				payload = data
			}
		}
		frames, err := codec.encodeProfile(h.Source, h.Target, h.Scope, h.Epoch, h.PairRevision, payload, 1, false, true)
		if err == nil {
			w.referencesSent.Add(1)
			current := 0
			for _, frame := range frames {
				current += len(frame)
			}
			w.rlv2Saved.Add(uint64(managedWSSWireSize(codec.mtu, len(original)) - current))
			if len(payload) < plain {
				w.packedRefSent.Add(1)
				// This is the incremental portion already included in rlv2Saved.
				w.packedRefSaved.Add(uint64(managedWSSWireSize(codec.mtu, plain) - current))
			}
		}
		return frames, err
	}
	// A confirmed retransmission reference wins above. A packed anchor
	// still requires a receipt before it can supply any future reference.
	if w.packetDeflate {
		if data := packWSSPacket(original); data != nil {
			frames, err := codec.encodeProfile(h.Source, h.Target, h.Scope, h.Epoch, h.PairRevision, data, 1, false, true)
			if err == nil {
				if mode == ordered.Anchor {
					_ = w.tx.Track(route, binary.BigEndian.Uint64(frames[0][56:64]), original)
				}
				w.packedSent.Add(1)
				w.packetBytesSaved.Add(uint64(managedWSSWireSize(codec.mtu, len(original)) - managedWSSWireSize(codec.mtu, len(data))))
			}
			return frames, err
		}
	}
	// Full anchors are byte-for-byte legacy v4 frames. A switch starts with
	// originals because an old scope or pair revision cannot supply a reference.
	frames, err := codec.encodeManagedTransport(h.Source, h.Target, h.Scope, h.Epoch, h.PairRevision, original)
	if err == nil && mode == ordered.Anchor {
		_ = w.tx.Track(route, binary.BigEndian.Uint64(frames[0][56:64]), original)
	}
	return frames, err
}

func managedWSSWireSize(mtu, nativeSize int) int {
	overhead := managedHeaderSize + tagSize
	limit := mtu - overhead
	fragments := (nativeSize + limit - 1) / limit
	return nativeSize + fragments*overhead
}

func orderedReceiptMAC(key, payload []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(payload)
	return mac.Sum(nil)[:16]
}

func (w *wssOrderedReliable) receiveReceipt(event string) error {
	data := []byte(event)
	if len(data) != orderedReceiptLength || string(data[:4]) != "ORA1" ||
		(data[4] != 'a' && data[4] != 'r') || !w.receiptRate.allow(1024, time.Now()) ||
		!hmac.Equal(data[13:], orderedReceiptMAC(w.peerKey, data[:13])) {
		return nil
	}
	w.tx.Receipt(binary.BigEndian.Uint64(data[5:13]), data[4] == 'r')
	return nil
}

func (w *wssOrderedReliable) stop() {
	if w != nil {
		w.stopOnce.Do(func() { close(w.done) })
	}
}

func (w *wssOrderedReliable) queueReceipt(id uint64) {
	select {
	case <-w.done:
	case w.pendingReceipts <- id:
	default:
	}
}

func (w *wssOrderedReliable) queueReset(id uint64) {
	w.resetID.Store(id)
	select {
	case <-w.done:
	case w.resetWake <- struct{}{}:
	default:
	}
}

func (w *wssOrderedReliable) writeReceipts() {
	for {
		select {
		case <-w.done:
			return
		case <-w.resetWake:
			if id := w.resetID.Swap(0); id != 0 {
				w.sendReceipt(id, 'r')
			}
		case id := <-w.pendingReceipts:
			w.sendReceipt(id, 'a')
		}
	}
}

func (w *wssOrderedReliable) sendReceipt(id uint64, event byte) {
	var data [orderedReceiptLength]byte
	copy(data[:4], "ORA1")
	data[4] = event
	binary.BigEndian.PutUint64(data[5:13], id)
	copy(data[13:], orderedReceiptMAC(w.sendKey, data[:13]))
	// WriteControl can run beside the existing single media writer. A failed
	// receipt never makes an anchor usable and cannot grant game authority.
	if w.conn.WriteControl(websocket.PongMessage, data[:], time.Now().Add(45*time.Millisecond)) == nil {
		w.receiptsSent.Add(1)
	}
}

func (w *wssOrderedReliable) receive(h Header, wire []byte) ([]byte, error) {
	if h.Ordered && len(wire) > 0 && wire[0] == packetDeflateToken {
		if !w.packetDeflate || h.PairRevision == 0 || h.Kind != 1 {
			return nil, errWire
		}
		unpacked, err := unpackWSSPacket(wire)
		if err != nil {
			return nil, err
		}
		// Expand only this datagram and then use the ordinary anchor path.
		// The caller retains h.Ordered for the existing expanded-byte debit.
		wire = unpacked
		h.Ordered = false
		w.packedReceived.Add(1)
	}
	if w.receiveDisabled {
		if h.Ordered {
			w.queueReset(h.Datagram)
			return nil, ordered.ErrReference
		}
		return wire, nil
	}
	if !h.Ordered {
		// Opaque legacy data and unqualified records always pass in full.
		if _, receipt, err := w.rx.Decode(orderedRoute(h), h.Datagram, wire, ordered.Anchor); err == nil && receipt {
			w.queueReceipt(h.Datagram)
		}
		return wire, nil
	}
	packedReference := len(wire) != 0 && wire[0] == referenceDeflateToken
	if packedReference {
		if !w.packetDeflate || !w.referenceDeflate || h.PairRevision == 0 || h.Kind != 1 {
			return nil, errWire
		}
		var err error
		wire, err = unpackWSSReference(wire)
		if err != nil {
			return nil, err
		}
	}
	original, _, err := w.rx.Decode(orderedRoute(h), h.Datagram, wire, ordered.Reference)
	if err != nil {
		w.receiveDisabled = true
		w.rx = ordered.Receiver{}
		w.queueReset(h.Datagram)
		return nil, err
	}
	w.referencesReceived.Add(1)
	if packedReference {
		w.packedRefReceived.Add(1)
	}
	return original, nil
}

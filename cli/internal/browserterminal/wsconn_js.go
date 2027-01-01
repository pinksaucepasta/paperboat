//go:build js && wasm

package browserterminal

import (
	"errors"
	"syscall/js"
)

// pageSocket is the page's own WebSocket.
type pageSocket struct {
	value    js.Value
	handlers []js.Func
}

func (connection *browserTerminal) openSocket(depth int) (*wsConn, error) {
	protocols := connection.config.Subprotocols
	ws, err := newWSConn(protocols, depth)
	if err != nil {
		return nil, err
	}
	constructor := js.Global().Get("WebSocket")
	if constructor.Type() != js.TypeFunction {
		return nil, errors.New("browser WebSocket is unavailable")
	}
	protocolArray := js.Global().Get("Array").New(len(protocols))
	for index, protocolName := range protocols {
		protocolArray.SetIndex(index, protocolName)
	}
	socket := &pageSocket{value: constructor.New(connection.config.URL, protocolArray)}
	socket.value.Set("binaryType", "arraybuffer")
	ws.socket = socket
	socket.handlers = append(socket.handlers,
		js.FuncOf(func(_ js.Value, _ []js.Value) any {
			ws.open()
			return nil
		}),
		js.FuncOf(func(_ js.Value, args []js.Value) any {
			if len(args) == 0 {
				ws.fail(errors.New("invalid WebSocket message"))
				return nil
			}
			eventData := args[0].Get("data")
			if eventData.Type() != js.TypeObject {
				ws.fail(errors.New("terminal transport must use binary WebSocket messages"))
				return nil
			}
			bytesValue := js.Global().Get("Uint8Array").New(eventData)
			length := bytesValue.Get("byteLength").Int()
			if length < 1 {
				ws.fail(errors.New("WebSocket message size is invalid"))
				return nil
			}
			ws.receive(byte(bytesValue.Index(0).Int()), length, func(data []byte) bool {
				return js.CopyBytesToGo(data, bytesValue.Call("subarray", 1)) == len(data)
			})
			return nil
		}),
		js.FuncOf(func(_ js.Value, _ []js.Value) any {
			ws.fail(errors.New("WebSocket transport failed"))
			return nil
		}),
		js.FuncOf(func(_ js.Value, args []js.Value) any {
			code, reason, clean := 0, "", false
			if len(args) > 0 && args[0].Type() == js.TypeObject {
				code = args[0].Get("code").Int()
				reason = args[0].Get("reason").String()
				clean = args[0].Get("wasClean").Bool()
			}
			ws.finish(closeFailure(code, reason, clean))
			return nil
		}),
	)
	for index, name := range pageSocketEvents {
		socket.value.Set(name, socket.handlers[index])
	}
	return ws, nil
}

var pageSocketEvents = []string{"onopen", "onmessage", "onerror", "onclose"}

func (s *pageSocket) state() socketState { return socketState(s.value.Get("readyState").Int()) }

func (s *pageSocket) protocol() string { return s.value.Get("protocol").String() }

func (s *pageSocket) buffered() int { return s.value.Get("bufferedAmount").Int() }

func (s *pageSocket) send(message []byte) (err error) {
	defer func() {
		if recover() != nil {
			// WebSocket.send may throw if the peer closes between readyState and send.
			err = errors.New("WebSocket send failed")
		}
	}()
	bytesValue := js.Global().Get("Uint8Array").New(len(message))
	if js.CopyBytesToJS(bytesValue, message) != len(message) {
		return errors.New("TLS record could not be copied to WebSocket")
	}
	s.value.Call("send", bytesValue.Get("buffer"))
	return nil
}

func (s *pageSocket) close(code int, reason string) { s.value.Call("close", code, reason) }

func (s *pageSocket) release() {
	for _, name := range pageSocketEvents {
		s.value.Set(name, js.Null())
	}
	for _, handler := range s.handlers {
		handler.Release()
	}
	s.handlers = nil
}

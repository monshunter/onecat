package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const websocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: stream <server|client> [options]")
	}
	var err error
	switch os.Args[1] {
	case "server":
		err = runServer(os.Args[2:])
	case "client":
		err = runClient(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func runServer(arguments []string) error {
	flags := flag.NewFlagSet("server", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:18080", "listen address")
	upstreamText := flags.String("upstream", "http://127.0.0.1:8080", "fallback upstream")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	upstream, err := url.Parse(*upstreamText)
	if err != nil {
		return err
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	mux := http.NewServeMux()
	mux.HandleFunc("/__onecat/ws", websocketHandler)
	mux.HandleFunc("/__onecat/sse", sseHandler)
	mux.Handle("/", proxy)
	server := &http.Server{
		Addr:              *listen,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	fmt.Printf("STREAM_ORIGIN_READY %s\n", listener.Addr())

	stopContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-stopContext.Done()
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownContext)
	}()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runClient(arguments []string) error {
	flags := flag.NewFlagSet("client", flag.ContinueOnError)
	publicIP := flags.String("ip", "", "gateway public IPv4")
	domain := flags.String("domain", "", "public route domain")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if *publicIP == "" || *domain == "" {
		return errors.New("--ip and --domain are required")
	}
	if err := verifyWebSocket(*publicIP, *domain); err != nil {
		return fmt.Errorf("WebSocket E2E: %w", err)
	}
	fmt.Println("WEBSOCKET_E2E_OK")
	if err := verifySSE(*publicIP, *domain); err != nil {
		return fmt.Errorf("SSE E2E: %w", err)
	}
	fmt.Println("SSE_E2E_OK")
	return nil
}

func websocketHandler(writer http.ResponseWriter, request *http.Request) {
	if !strings.EqualFold(request.Header.Get("Upgrade"), "websocket") || !headerContains(request.Header, "Connection", "upgrade") {
		http.Error(writer, "websocket upgrade required", http.StatusBadRequest)
		return
	}
	key := request.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(writer, "missing websocket key", http.StatusBadRequest)
		return
	}
	hijacker, ok := writer.(http.Hijacker)
	if !ok {
		http.Error(writer, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	connection, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer connection.Close()
	acceptHash := sha1.Sum([]byte(key + websocketGUID))
	fmt.Fprintf(buffered, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(acceptHash[:]))
	if err := buffered.Flush(); err != nil {
		return
	}
	opcode, payload, err := readWebSocketFrame(buffered.Reader)
	if err != nil {
		return
	}
	_ = writeWebSocketFrame(connection, opcode, payload)
}

func sseHandler(writer http.ResponseWriter, _ *http.Request) {
	flusher, ok := writer.(http.Flusher)
	if !ok {
		http.Error(writer, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	for index := 1; index <= 3; index++ {
		fmt.Fprintf(writer, "data: onecat-sse-%d\n\n", index)
		flusher.Flush()
		if index < 3 {
			time.Sleep(time.Second)
		}
	}
}

func verifyWebSocket(publicIP, domain string) error {
	connection, err := tls.DialWithDialer(
		&net.Dialer{Timeout: 5 * time.Second},
		"tcp",
		net.JoinHostPort(publicIP, "443"),
		&tls.Config{MinVersion: tls.VersionTLS12, ServerName: domain},
	)
	if err != nil {
		return err
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		return err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	request := fmt.Sprintf("GET /__onecat/ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", domain, key)
	if _, err := io.WriteString(connection, request); err != nil {
		return err
	}
	reader := bufio.NewReader(connection)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		return fmt.Errorf("upgrade returned HTTP %d", response.StatusCode)
	}
	expectedHash := sha1.Sum([]byte(key + websocketGUID))
	if response.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(expectedHash[:]) {
		return errors.New("server returned an invalid WebSocket accept value")
	}
	payload := []byte("onecat-websocket")
	if err := writeMaskedWebSocketFrame(connection, 1, payload); err != nil {
		return err
	}
	opcode, echoed, err := readWebSocketFrame(reader)
	if err != nil {
		return err
	}
	if opcode != 1 || string(echoed) != string(payload) {
		return fmt.Errorf("unexpected echo opcode=%d payload=%q", opcode, echoed)
	}
	return nil
}

func verifySSE(publicIP, domain string) error {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, net.JoinHostPort(publicIP, "443"))
		},
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: domain},
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	response, err := client.Get("https://" + domain + "/__onecat/sse")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		return fmt.Errorf("unexpected SSE response status=%d content-type=%q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	start := time.Now()
	reader := bufio.NewReader(response.Body)
	events := 0
	for events < 2 {
		line, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		if strings.HasPrefix(line, "data: onecat-sse-") {
			events++
		}
	}
	if time.Since(start) < 900*time.Millisecond {
		return errors.New("SSE events were buffered instead of arriving incrementally")
	}
	return nil
}

func headerContains(header http.Header, name, value string) bool {
	for _, item := range strings.Split(header.Get(name), ",") {
		if strings.EqualFold(strings.TrimSpace(item), value) {
			return true
		}
	}
	return false
}

func readWebSocketFrame(reader *bufio.Reader) (byte, []byte, error) {
	first, err := reader.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	second, err := reader.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	opcode := first & 0x0f
	masked := second&0x80 != 0
	length := int64(second & 0x7f)
	switch length {
	case 126:
		bytes := make([]byte, 2)
		if _, err := io.ReadFull(reader, bytes); err != nil {
			return 0, nil, err
		}
		length = int64(bytes[0])<<8 | int64(bytes[1])
	case 127:
		return 0, nil, errors.New("64-bit WebSocket frame is not supported by this test")
	}
	if length > 1<<20 {
		return 0, nil, errors.New("WebSocket frame is too large")
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(reader, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for index := range payload {
			payload[index] ^= mask[index%4]
		}
	}
	return opcode, payload, nil
}

func writeWebSocketFrame(writer io.Writer, opcode byte, payload []byte) error {
	if len(payload) >= 126 {
		return errors.New("test payload is too large")
	}
	frame := append([]byte{0x80 | opcode, byte(len(payload))}, payload...)
	_, err := writer.Write(frame)
	return err
}

func writeMaskedWebSocketFrame(writer io.Writer, opcode byte, payload []byte) error {
	if len(payload) >= 126 {
		return errors.New("test payload is too large")
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	frame := []byte{0x80 | opcode, 0x80 | byte(len(payload))}
	frame = append(frame, mask[:]...)
	for index, value := range payload {
		frame = append(frame, value^mask[index%4])
	}
	_, err := writer.Write(frame)
	return err
}

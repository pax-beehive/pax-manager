package manager

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type disconnectedConversationWriter struct{ *httptest.ResponseRecorder }

func (w disconnectedConversationWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

type failedConversationFlushWriter struct{ *httptest.ResponseRecorder }

func (w failedConversationFlushWriter) FlushError() error { return io.ErrClosedPipe }

func TestConversationResponseStreamGivenFullBufferThenDetaches(t *testing.T) {
	ctx, detach := context.WithCancel(t.Context())
	defer detach()
	stream := conversationResponseStream{ctx: ctx, detach: detach, events: make(chan []byte, 1)}
	payload := []byte("first event")
	written, err := stream.Write(payload)
	require.NoError(t, err)
	assert.Equal(t, len(payload), written)
	payload[0] = 'x'

	_, err = stream.Write([]byte("next event"))
	require.NoError(t, err)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	assert.Equal(t, "first event", string(<-stream.events))
	_, err = stream.Write([]byte("event after detach"))
	require.NoError(t, err)
	assert.Empty(t, stream.events)
}

func TestConversationResponseStreamGivenFlushFailureThenStopsRelaying(t *testing.T) {
	ctx, detach := context.WithTimeout(t.Context(), time.Second)
	defer detach()
	stream := conversationResponseStream{ctx: ctx, detach: detach, events: make(chan []byte, 2)}
	_, err := stream.Write([]byte("first event"))
	require.NoError(t, err)
	_, err = stream.Write([]byte("next event"))
	require.NoError(t, err)
	close(stream.events)
	recorder := httptest.NewRecorder()
	stream.relay(failedConversationFlushWriter{recorder})
	assert.Equal(t, "first event", recorder.Body.String())
}

func TestConversationGivenDisconnectedClientThenObserverCanReplayCompletedTurn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failOnWrite bool
	}{
		{name: "request canceled after dispatch"},
		{name: "first response write fails", failOnWrite: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := testServer(t, "todd@example.com")
			fixture := testNodeAgent(t, srv, "todd@example.com")
			const sessionID = "sess-disconnect"
			const nativeID = "native-disconnect"
			createConversationTestSession(t, srv, fixture, sessionID, nativeID)

			server := httptest.NewServer(http.HandlerFunc(srv.handleAgentACPTunnel))
			defer server.Close()
			agentWS, _, err := websocket.DefaultDialer.Dial(
				"ws"+strings.TrimPrefix(
					server.URL,
					"http",
				)+"/api/v1/agent/tunnel?agent_id="+fixture.agentID,
				http.Header{"X-Pax-Key": []string{fixture.nodeAPIKey}},
			)
			require.NoError(t, err)
			defer func() { _ = agentWS.Close() }()
			completeMockAgentReconcile(t, agentWS, fixture.agentID, 1)
			waitACPTunnelAgentRegistered(t, srv, fixture.agentID, "")

			requestCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request := httptest.NewRequestWithContext(
				requestCtx,
				http.MethodPost,
				"/api/v1/user/self/nodes/"+fixture.nodeID+"/agents/"+fixture.agentID+"/conversation",
				strings.NewReader(`{"session_id":"`+sessionID+`","input":"finish in background"}`),
			)
			request.Header.Set("X-User-Email", fixture.userEmail)
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			var writer http.ResponseWriter = recorder
			if tc.failOnWrite {
				writer = disconnectedConversationWriter{recorder}
			}
			requestDone := make(chan struct{})
			go func() {
				defer close(requestDone)
				srv.handleConversation(writer, request)
			}()

			promptEnv := readNextManagerToAgentData(t, agentWS)
			assertACPMethod(t, promptEnv.Payload, "session/prompt")
			turnID := promptEnv.Metadata["turn_id"]
			promptID := acpPayloadRequestID(t, promptEnv.Payload)
			if !tc.failOnWrite {
				cancel()
			}
			select {
			case <-requestDone:
			case <-time.After(3 * time.Second):
				t.Fatal("conversation response did not detach")
			}

			writeAgentDataFrame(t, agentWS, promptEnv.QueueID, 1, json.RawMessage(
				`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"`+nativeID+
					`","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"background reply"}}}}`,
			))
			writeAgentDataFrame(t, agentWS, promptEnv.QueueID, 2, json.RawMessage(
				`{"jsonrpc":"2.0","id":`+promptID+`,"result":{"stopReason":"end_turn"}}`,
			))

			observerCtx, cancelObserver := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancelObserver()
			observer := httptest.NewRequestWithContext(
				observerCtx,
				http.MethodGet,
				"/api/v1/user/self/agents/"+fixture.agentID+"/sessions/"+sessionID+"/events?turn_id="+turnID,
				nil,
			)
			observer.Header.Set("X-User-Email", fixture.userEmail)
			observerResp := httptest.NewRecorder()
			srv.handleSessionObserverEvents(observerResp, observer)
			require.Equal(t, http.StatusOK, observerResp.Code, observerResp.Body.String())
			assert.Contains(t, observerResp.Body.String(), "background reply")
			completed := requireConversationEvent(
				t,
				decodeConversationEvents(t, observerResp.Body.Bytes()),
				"turn_done",
			)
			assert.Equal(t, turnID, completed.TurnID)
		})
	}
}

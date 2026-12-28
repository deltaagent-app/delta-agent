// Package herdr is a client for the Herdr terminal workspace manager's
// unix-socket API, plus headless session bootstrap.
//
// Herdr speaks newline-delimited JSON over a unix stream socket. A request is
//
//	{"id":"<unique>","method":"workspace.create","params":{...}}
//
// and is answered by a frame carrying the same id and either "result" or
// "error". Unsolicited notifications arrive on the same connection without an
// id: they carry "event" and "data" instead. The client correlates responses
// by id and delivers notifications on the channel returned by Events.
//
// The server answers exactly one request per control connection and then closes
// it. Ordinary calls therefore reserve a capacity slot, dial a fresh exclusive
// connection, write one request, read its response, and close the connection.
// A semaphore caps simultaneous control connections and never pipelines
// requests. Event subscriptions share one dedicated connection, which carries
// a single events.subscribe request and the notifications that follow it; it is
// never used for ordinary calls. If it is lost, a supervisor redials and
// re-sends the desired subscriptions, so Events and Done stay open until Close.
//
// New is the strict constructor: it does not start a server unless AutoStart is
// set and it fails when the socket is unavailable. NewReconnecting instead
// returns immediately and keeps retrying EnsureSession/Ping in the background;
// it is what the server uses so a herdr restart does not strand the process.
// EnsureSession performs the headless bootstrap used by AutoStart and never
// stops a running server.
package herdr

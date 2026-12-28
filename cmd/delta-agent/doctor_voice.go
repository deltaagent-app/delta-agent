package main

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// doctorVoiceTimeout bounds doctor's test of the dictation endpoint.
const doctorVoiceTimeout = 20 * time.Second

// The dictation check. {host} is the endpoint's host and port, never its
// path or query.
var (
	placeServer = i18n.Define("server.health.place.server", "Settings › Server",
		"Settings › Health: a place in the panel a fix links to (the server's settings, dictation among them).")
	msgVoiceTitle = i18n.Define("server.health.voice.title", "Dictation",
		"Doctor: the title of the dictation check (speech to text in the Agent chat).")
	msgVoiceOK = i18n.Define("server.health.voice.ok",
		"the speech-to-text endpoint at {host} answered a second of silence in {ms} ms",
		"Doctor: the dictation endpoint works. {host} is a host name and port; {ms} a number of milliseconds.")
	msgVoiceOffline = i18n.Define("server.health.voice.offline",
		"the speech-to-text endpoint at {host} was not tested: offline mode holds endpoints on other machines",
		"Doctor: dictation's endpoint is on another machine and offline mode is on, so it was not tried. {host} is a host name and port.")
	msgVoiceUnreachable = i18n.Define("server.health.voice.unreachable",
		"the speech-to-text endpoint at {host} cannot be reached",
		"Doctor: no answer came from dictation's endpoint. {host} is a host name and port.")
	msgVoiceRefused = i18n.Define("server.health.voice.refused",
		"the speech-to-text endpoint at {host} refused the test{status, select, none {} other { (HTTP {status})}}",
		"Doctor: dictation's endpoint answered with an error. {host} is a host name and port; {status} an HTTP status code.")
	msgVoiceNotSent = i18n.Define("server.health.voice.notSent",
		"the speech-to-text endpoint at {host} was not tested: its key cannot be read",
		"Doctor: the key for dictation's endpoint could not be read, so nothing was sent. {host} is a host name and port.")
	msgVoiceFailedExplain = i18n.Define("server.health.voice.failed.explain",
		"Every recording in the Agent chat fails until the endpoint answers. Tasks are not affected.",
		"Doctor: what a failing dictation endpoint means.")
	msgVoiceFix = i18n.Define("server.health.voice.fix",
		"Start the speech-to-text server, or change the endpoint or its key under Settings › Server and press Test",
		"Doctor: how to fix a failing dictation endpoint. Test is a button's label.")
	msgVoiceKeyUnchecked = i18n.Define("server.health.voice.keyUnchecked",
		"the speech-to-text endpoint at {host} answers; its key was not checked because the secrets key opens only in the server",
		"Doctor: dictation's endpoint answered, but the key Settings holds is sealed and doctor cannot open it. {host} is a host name and port.")
	msgVoiceKeyUncheckedFix = i18n.Define("server.health.voice.keyUnchecked.fix",
		"Press Test under Settings › Server to try the endpoint with its key",
		"Doctor: how to check the dictation key. Test is a button's label.")
)

// checkVoice sends a second of silence to a configured dictation endpoint
// with the key recordings carry, and reports one that does not answer or
// refuses. Only doctor runs it: the server's Health panel would send it on
// every visit, and Settings › Server has a Test button.
func checkVoice(ctx context.Context, env checkEnv, rep health.Reporter) {
	v := env.cfg.Voice
	if v.TranscribeURL == "" {
		return
	}
	u, err := url.Parse(v.TranscribeURL)
	if err != nil || u.Host == "" {
		return
	}
	c := health.Check{ID: "outbound.voice", Group: health.GroupOutbound}
	c.Title, c.TitleMsg = msgVoiceTitle.Say(nil)
	args := i18n.Args{"host": u.Host, "status": "none"}
	if env.cfg.Network.Offline && !config.IsLoopbackHost(u.Hostname()) {
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgVoiceOffline.Say(args)
		rep.Check(c)
		return
	}
	var st *store.Store
	if s, err := store.OpenReadOnly(ctx, env.cfg.Server.DB); err == nil {
		defer s.Close()
		st = s
	}
	tctx, cancel := context.WithTimeout(ctx, doctorVoiceTimeout)
	defer cancel()
	res, err := orchestrator.TestVoiceOffline(tctx, env.cfg, st)
	if err != nil {
		res = &orchestrator.VoiceTest{Error: err.Error()}
	}
	c.Detail = res.Error
	fix := health.NewFix(msgVoiceFix, nil).WithLink("/settings#voice", placeServer)
	switch {
	case res.KeyUnchecked && res.Reached:
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgVoiceKeyUnchecked.Say(args)
		c.Detail = ""
		c.Fix = health.NewFix(msgVoiceKeyUncheckedFix, nil).WithLink("/settings#voice", placeServer)
	case res.OK:
		c.Status = health.OK
		args["ms"] = strconv.FormatInt(res.TookMS, 10)
		c.Summary, c.SummaryMsg = msgVoiceOK.Say(args)
	case !res.Sent:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgVoiceNotSent.Say(args)
		c.Explain, c.ExplainMsg = msgVoiceFailedExplain.Say(nil)
		c.Fix = fix
	case res.Reached:
		c.Status = health.Warn
		if res.Status != 0 {
			args["status"] = strconv.Itoa(res.Status)
		}
		c.Summary, c.SummaryMsg = msgVoiceRefused.Say(args)
		c.Explain, c.ExplainMsg = msgVoiceFailedExplain.Say(nil)
		c.Fix = fix
	default:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgVoiceUnreachable.Say(args)
		c.Explain, c.ExplainMsg = msgVoiceFailedExplain.Say(nil)
		c.Fix = fix
	}
	rep.Check(c)
}

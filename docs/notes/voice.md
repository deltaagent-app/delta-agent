# Voice: where audio goes

Decided on 21 December 2026, when dictation and Read aloud were added to the
Agent chat. The product question was
which speech provider to use, given that a recording of someone's voice is
the most personal input the app takes.

## Decision

**Dictation goes to an endpoint the admin chooses, local first.** Delta
Agent speaks the OpenAI-style `POST /v1/audio/transcriptions` protocol to
`[voice] transcribe_url`. The recommended setup is whisper.cpp's server on
loopback: audio never leaves the machine, no key is needed, and it works
in offline mode. A hosted API is allowed, with its key in a write-only
`api_key_file`. Offline mode refuses it, and the consent dialog says that
audio leaves the machine and names the service.

**Read aloud uses the device's own voices.** The browser's speechSynthesis
runs with `localService` voices only. There is no server side and nothing
to configure. A device without such a voice shows no button.

## Alternatives

| Option | Why not |
| --- | --- |
| Browser Web Speech recognition | Where audio goes depends on the browser, not the admin. Chrome sends it to Google unless the on-device pack is installed (desktop Chrome 139+ only, `processLocally`). Safari uses Apple's servers, and Firefox has none. The consent dialog could not say truthfully where audio goes. |
| A hosted API only | Every recording would leave the machine, and offline installs would have no dictation. |
| Bundle a speech engine | Hundreds of MB of model and native code in a single Go binary, for a feature that is off by default. |
| Server-side text to speech | Reply text would travel again for no gain over on-device voices. It may come later if on-device voices prove too poor. |

## What the design holds to

- **Off by default.** No `transcribe_url` means no microphone button and a
  409 `voice_off` from the API. Read aloud does nothing until a person
  selects it.
- **Consent before first use.** The dialog names the provider, the host and
  whether it is this machine. Consent is kept per destination in the
  browser, so changing the endpoint asks again. Each recording carries the
  destination agreed to when it started, and the server refuses it with 409
  `voice_moved` when the endpoint is another one by then: a browser can miss
  the event, and a recording can outlast the change.
- **Nothing is sent until the person sends it.** The text is appended to
  the composer's draft, focus returns there, and only Send sends it.
- **No audio is stored.** The browser keeps samples in memory and drops
  them after the request. The server reads the body into memory, passes it
  on once, and logs only the length and the host. The upload is WAV (16 kHz
  mono PCM), which whisper.cpp reads without ffmpeg. 180 seconds is at most
  about 5.8 MB.
- **Keyboard and phone.** The microphone is a regular button after the
  message box in tab order. Esc discards a recording before it reaches the
  composer's Esc (stop the reply). The recording strip drops its words at
  390 px wide.

The rules a reader needs are in [privacy.md](../privacy.md#voice), the setup
in [user/guides/voice.md](../user/guides/voice.md) and the API in
[contracts/api.md](../contracts/api.md#voice).

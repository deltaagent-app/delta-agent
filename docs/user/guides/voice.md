# Voice in the Agent chat

People can dictate a message to Agent and have a reply read aloud. Both do
nothing until someone uses them. Dictation also stays hidden until an admin
chooses where recordings are turned into text. What leaves the machine is
in [Privacy: Voice](/docs/privacy.md#voice).

## Set up dictation

Delta Agent does not recognise speech itself. It passes each recording to
an OpenAI-compatible `/v1/audio/transcriptions` endpoint. An admin names it
under **Settings › Server › Dictation**, where it applies at once, or in
`config.toml`, which takes a restart. Settings shows which of the two is in
force, and **Reset to …** goes back to the file.

**On this machine (recommended).** [whisper.cpp](https://github.com/ggml-org/whisper.cpp)'s
server keeps audio on the machine, needs no key and works in
[offline mode](/docs/user/concepts/safety.md#privacy-and-offline-mode):

```sh
whisper-server -m models/ggml-base.bin --host 127.0.0.1 --port 8178 \
  --inference-path /v1/audio/transcriptions
```

Then enter `http://127.0.0.1:8178/v1/audio/transcriptions` as the endpoint,
a name people will recognise such as "whisper.cpp on this server" as the
provider, and optionally a language (empty lets the engine detect it).

**A hosted API.** Any service with the same endpoint works. Each recording
then leaves the machine under that service's terms, and the chat says so
before a person's first recording. Paste the service's key under **API key**:
it is sealed with the [secrets key](/docs/user/guides/secrets-key.md),
never shown again, and sent only to the endpoint it was set for. Pointing
dictation at another host leaves the key unsent until you set one for the
new host. In offline mode a hosted endpoint is refused. An `http://` URL is
accepted only for a loopback host.

**Test** sends one second of silence to the endpoint and says whether it
answered, refused (with the service's reason, never the URL or key) or
could not be reached. For a hosted endpoint that second of silence leaves
the machine too. `delta-agent doctor` runs the same test and warns when the
endpoint does not answer.

The same settings in `config.toml` still work, with the key in a file
readable only by the server's user. A key set in Settings for the endpoint
is sent instead of the file:

```toml
[voice]
transcribe_url = "https://api.openai.com/v1/audio/transcriptions"
provider = "OpenAI"
model = "whisper-1"
api_key_file = "~/.config/delta-agent/voice.key"
```

Delta Agent never shows, logs or exports a key. Every key is described in
the [configuration reference](/docs/configuration.md#voice).

## Dictate a message

1. Select the microphone beside **Send** (Tab reaches it from the message
   box). The first time, and again when an admin changes the endpoint, a
   dialog names where audio goes and whether that is this machine. Choose
   **Start recording**. The browser may then ask for the microphone.
2. Speak. The footer shows a green lamp and the time, up to 3 minutes.
   Recording stops by itself at the limit.
3. Select **Stop** or the microphone again. The text is added to your
   message, where you edit it. Nothing is sent until you press **Send**.

**Discard** or Esc drops the recording, or the request for its text. So
does leaving the thread. The browser keeps the recording only in memory,
and Delta Agent passes it on without writing it anywhere.

Browsers allow the microphone only on a secure page: `https://` or
`localhost`. To dictate on a phone, reach Delta Agent through
[remote access](/docs/guides/remote.md) over HTTPS.

## Read a reply aloud

Each reply has a speaker button beside **Copy**. It reads the reply with a
voice the device runs itself, skipping code blocks and links. Select it
again, or press Esc, to stop. Opening another thread also stops it. Network
voices, such as Chrome's Google voices, are never used, so the button is
missing on a device without a voice of its own. On Linux, browsers get
on-device voices from speech-dispatcher (with espeak-ng, for example).

## When it does not work

| Message | What to do |
| --- | --- |
| The browser blocked the microphone | Allow the microphone for this site in the browser's site settings. |
| The microphone needs a secure address | Open Delta Agent at an `https://` address or on `localhost`. |
| Dictation is unavailable while Delta Agent is offline | The endpoint is hosted. Use one on this machine, or leave offline mode. |
| An admin changed where dictation goes | The endpoint changed after you agreed to the old one, so your recording was sent to neither. Read where audio goes now, then record again. |
| Your recording could not be turned into text | The endpoint failed or is not running; the message carries its reason. The server log names the endpoint's host. |
| No speech was heard | Nothing was recognised. Speak closer to the microphone, or check the input device. |

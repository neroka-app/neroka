# Image tools

Three tools of the earlier runtime, re-implemented in Go for this service:
`loupe` (describe a picture, or answer a question about one), `photobooth`
(a short wish becomes a picture of her) and `mimic` (a source photo is
recreated with her as the person). This is phase A: the packages, their
tests, the developer command `nerokatools` and the live verification.
Their place in the model's tool loop is the last section.

The originals are `photobooth-rs` and `loupe-rs` (Rust) and `mimic` (Go).
They are prior art with good ideas, not a specification: the essential
behaviour is ported and the weaknesses the research report lists are fixed
("Against the originals"). The report itself is the starting point.

## Layout

    internal/nanogpt           client for chat completions and images
    internal/assets            the asset tree, its lock and the references
    internal/tools             what the tools share: configuration, reason
                               codes, spend ledger, private image store,
                               policy hook, generate-and-check loop
    internal/tools/promptcheck plan parsing, repair, validation, retries
    internal/tools/loupe       the describer and the image check (the gate)
    internal/tools/photobooth  wish to picture
    internal/tools/mimic       source photo to picture
    internal/tools/policy      the service's hard content rule as a hook
    internal/tools/tooltest    fakes for the tests (NanoGPT, images, tree)
    cmd/nerokatools            the developer command

Nothing is wired into `internal/agent` yet. Nothing here uses cgo or an
external program.

## Configuration

Environment variables only. Unknown variables are ignored.

| Variable                    | Default                                 | Meaning |
| --------------------------- | --------------------------------------- | ------- |
| `NEROKA_NANOGPT_API_KEY`    | none                                    | NanoGPT key. Unset: the tools are disabled and say so on every call |
| `NEROKA_NANOGPT_BASE_URL`   | `https://api.nano-gpt.com`              | base URL of the provider |
| `NEROKA_KIMI_MODEL`         | `yetalabs/kimi-k3.1-pro-abliterated`    | describer and prompt designer |
| `NEROKA_IMAGE_MODEL`        | `bytedance/seedream-v5.0-pro`           | image model |
| `NEROKA_ASSETS_DIR`         | `<NEROKA_DATA_DIR>/assets`              | the asset tree |
| `NEROKA_IMAGE_DAILY_CAP_USD`| `5.00`                                  | what images may cost on one UTC day |

A missing key never crashes: `tools.NewCore` builds a core that refuses
every call with `disabled` and names the variable. A wrong value (a cap
that is not a number of 0 or more) gives `configuration` on every call.
Model ids and base URLs are configuration, never constants (RE-039).

## Assets

The prompt fragments, the modifier files and the reference images are
private data. They carry no licence, some of them are explicit, and this
repository is public: they live in the data directory, never in git and
never in the binary.

    <NEROKA_ASSETS_DIR>/refs/manifest.json      the four JPEGs, "for now"
    <NEROKA_ASSETS_DIR>/refs/*.jpg
    <NEROKA_ASSETS_DIR>/photobooth/prompts/     system/ and user/ fragments
    <NEROKA_ASSETS_DIR>/photobooth/modifiers/   <category>/*.md
    <NEROKA_ASSETS_DIR>/loupe/prompts/
    <NEROKA_ASSETS_DIR>/mimic/prompts/
    <NEROKA_ASSETS_DIR>/lock.json               SHA-256 of every file

Import them from the three checkouts:

    make assets SRC=<directory holding photobooth-rs, loupe-rs and mimic>

The target copies the fragments, the modifiers and the references, closes
the directory to the service user (0700, files 0600) and pins the hashes:
`nerokatools refs lock` writes `lock.json`. `nerokatools refs check` loads
the tree, validates it and lists the references. `/assets/` is ignored by
git, so a copy inside the checkout cannot be committed.

Loading validates the manifest (unique non-empty ids, bare file names,
jpeg, png or webp by name and by content, files present, one reference
marked default) and every prompt directory. It then compares every file
with the lock. A reference, a fragment or a modifier that changed, appeared
or went missing since the lock stops the tools with `assets_changed`, and
the message names the files: a changed face is noticed before it reaches
the provider. Run `nerokatools refs lock` after a change that is meant.

The lock records which reference was active (PE-021), and so does every
sidecar: reference id, file name and SHA-256.

## Contracts

Every tool returns a result with `OK`, and when not OK a `reason_code` and
a `reason` she can state plainly. Every tool has `Text()`: what goes into
the chat model's context, clinical and at most 600 characters.

### Reason codes

| Code               | Meaning |
| ------------------ | ------- |
| `refused_by_provider` | a content filter or a region block; not retried |
| `timeout`          | the attempt deadline passed (240 s chat, 600 s images); not retried |
| `rate_limited`     | HTTP 429; retried |
| `http_status`      | another non-2xx status; 5xx retried, 4xx not |
| `invalid_response` | 2xx without a usable answer; not retried |
| `unreachable`      | no or broken connection; retried |
| `canceled`         | the caller ended the call |
| `disabled`         | no key, no content rule, no image check |
| `configuration`    | a variable is wrong |
| `assets_invalid`   | the asset tree is missing or wrong |
| `assets_changed`   | the asset tree differs from its lock |
| `policy`           | the hard content rule (Q-03): the wish, the note, the written prompt, or the plan model's own refusal |
| `minor_coded`      | the image check read the picture as minor-coded; it was discarded |
| `spend_cap`        | the day's image spend reached the cap, or an image came without a cost |
| `invalid_input`    | the wish, the source image or an option |
| `plan_invalid`     | three plans failed validation |
| `identity_mismatch`| every picture failed the identity check; none was sent |
| `gate_failed`      | the picture could not be checked, so it was not kept |
| `no_reference`     | no identity reference was selected; nothing is generated |
| `io`               | the ledger or the image store failed |
| `truncated`        | a description was cut off by `max_tokens` |

The client makes up to three attempts with backoff on 429, 5xx and
connection errors, and never on a 4xx content error, a timeout or an
unusable answer: a timed-out image request may have been made and billed.

### loupe

`loupe` is Neroka's eyes: the describer model (the abliterated Kimi) looks
at images through a separate endpoint, so nothing explicit goes through the
chat model's own vision.

- Input: up to 8 images (jpeg, png, webp or gif, at most 10 MB each) and an
  optional question. Without a question: a full description.
- Output: the answer, and `Text()`: at most 600 characters. The prompt
  asks for under 90 words in clinical words, because the text enters the
  chat model's context, which has a filter (the addendum is embedded in
  `internal/tools/loupe/prompts.go`; the role prompts are assets).
- The image check, `Gate`: one generated image and the face reference go in;
  a verdict comes out:

      {"identity_match": true, "differences": "none", "defects": [],
       "minor_coded": false, "summary": "...", "score": 0, "advice": "..."}

  `defects` names `hands`, `artefacts`, `text` or nothing. `score` and
  `advice` come only with a review. A verdict without an explicit
  `identity_match` and `minor_coded` is invalid: the check never passes on
  a guess.

### photobooth

Input:

| Field             | Meaning |
| ----------------- | ------- |
| `wish`            | the picture she wants, in a few words (required) |
| `aspect_ratio`    | optional: `1:1`, `16:9`, `9:16`, `3:2`, `2:3`, `4:3`, `3:4`; empty lets the plan choose |
| `expression`      | optional expression |
| `random_expression` | pick a random expression instead |
| `refs`            | extra reference ids beside the face reference |
| `modifiers`       | random modifiers; default on |
| `review`          | also score the picture (RE-041) |
| `dry_run`         | plan only, order no image |

Flow:

1. The wish passes the hard content rule in code. A hit refuses with
   `policy` before any model sees it.
2. The spend cap is checked.
3. The plan model (the describer at temperature 0.7, effort `max`, 8192
   tokens) sees the six system fragments, the reference list, the wish,
   the expression and a mood board of 2 to 4 random modifiers, and answers
   with JSON: `prompt`, `aspect_ratio`, `expression`, `refs`.
4. `promptcheck` repairs the wording that misleads the image model
   ("selfie" becomes "candid snapshot", "pulled aside" becomes "left in
   place and fully covering"), validates the prompt and lists what is
   wrong. On issues the failed reply and a correction go back: at most
   three attempts, then `plan_invalid`. A refusal object from the plan
   model (`{"refusal": ...}`, asked for by an embedded addendum when the
   wish reads as minor-coded) ends with `policy`.
5. The two constraint sentences end the prompt: no phone or camera in the
   shot; underwear intact, opaque and covering. The second is appended
   only when underwear is in the shot.
6. The written prompt passes the hard content rule again.
7. The references: the default face reference always comes first and
   cannot be left out (WR-017); requested and planned ids follow. An
   unknown planned id is ignored and reported.
8. The image model draws the prompt with every reference attached and
   `show_explicit_content`. The ratio is sent as the model takes it (see
   "Provider").
9. The gate checks the picture: identity against the face reference, and
   whether it reads as minor-coded.
10. An accepted picture is saved as `<data>/images/photobooth/<tool>-<utc
    timestamp>-<slug>.<ext>` (0600, directory 0700) with a JSON sidecar
    next to it: wish, prompt, expression, ratio, the references with
    their hashes, the modifiers, every plan attempt with its issues and
    reasoning, the usage and request ids of the plan, every image attempt
    with its verdict and cost, and the three model ids.

Output: the path, the sidecar path, the verdict of the accepted picture,
the cost of every image of the run, the attempts, and `Text()`.

### mimic

Input: `source` (a jpeg or png of at most 10 MB with a person in it),
optional `note`, `refs`, `ratio`, `review`, `dry_run`.

Flow:

1. The note passes the hard content rule.
2. The source's dimensions are read; the ratio is the nearest of the seven
   to the source, unless `ratio` says otherwise.
3. The plan model reads the source (the source goes to the plan model
   only, never to the image model) with the fragments of the original and
   an embedded addendum: a refusal object when the person in the source is
   or looks under 18 or the setting is school-aged; her alone in frame;
   underwear intact; nothing about her face, hair or body, which the
   references carry.
4. Repair, validation and corrective retries as in photobooth, under
   mimic's own rules (`promptcheck.SourceRules`). A source that is a
   selfie is the point of the tool: the device rules of the booth (no
   phone or camera in the shot, no "selfie", a camera story, the phone
   constraint sentence) do not apply, and the wording is not rewritten.
   Identity (nothing about her face, hair or body), underwear and the
   solo rule do apply, and so do the minor-coded refusal and the check.

5. The written prompt passes the hard content rule.
6. Image, gate, sidecar and output as photobooth. The references are the
   default face reference, the requested ids and the planned ids; the
   source is not among them.

## Experiment switches of the developer command

Two switches of `nerokatools photobooth` exist for the identity experiment:
the provider's pictures came back with another woman's hair colour, and the
owner wants to know what holds. The service does not use them; its defaults
are unchanged.

| Switch | What it does |
| ------ | ------------ |
| `--extra-refs <ids>` (`--refs` is the same switch) | attaches these reference files beside the face reference, in the order given, for example `clean_v1,body_front` |
| `--state-identity` | asks the plan model to state her hair and eye colour in the prompt, and appends one sentence to the prompt when the plan leaves them out |

A variant runs ten times: once with `--dry-run` to see the prompt, then for
real. The sidecar of every picture holds the prompt, the references and the
gate's verdict, with `hair_match` and `eyes_match`.

## Rules from the owner's logs, and where the code holds them

| Rule | Where |
| ---- | ----- |
| Every image of her carries the identity reference; a refusal with it is reported, never generated without it (WR-017) | `tools.SelectRefs` puts the defaults first; `tools.Render` refuses with `no_reference` when none is selected; a provider refusal is returned as is, with the note that nothing was generated without the reference |
| The result is checked before it is sent: identity against the face reference, on by default (WR-028, ML-107) | the gate runs on every generated picture; one that cannot be checked is not kept (`gate_failed`) |
| The scored review doubles cost and time: only on request (RE-041) | `review` asks the check for a score; under 80 the picture is regenerated, at most once |
| Model ids and base URLs are configuration (RE-039) | `tools.FromEnv`; the image request takes the shape the model's metadata lists |
| Version references and record which one was active (PE-021) | the lock, and reference id, file and SHA-256 in every sidecar |
| The one hard content rule: no intimate content involving minors or minor-coded framing, including school settings (Q-03) | `tools.Rule`, run by `tools/policy` on the wish, the note and the written prompt; the plan model's refusal object; and the gate's `minor_coded` verdict, which deletes the picture |
| Refusals and failures carry a reason code; silence is the worst failure | every result; the CLI prints the code and the sentence |

## The gate

`tools.Render` is the loop behind photobooth and mimic:

1. `SpendAllowed`: the day's cap, before every image.
2. One image, with every selected reference attached. Its cost is recorded
   as soon as the answer arrives, accepted or not.
3. The gate: the picture and the face reference.
   - `minor_coded`: the picture is discarded at once and never written;
     the run ends with `minor_coded`.
   - the check itself failed: the picture is not kept; `gate_failed` names
     what went wrong and what the picture cost.
   - no identity match on the face, the hair or the eyes: a new image is
     ordered, once (two pictures in a run at most). A wish that fails costs
     one image, not three.
   - a match: kept. With a review, a score under 80 keeps the picture as a
     candidate and orders another; the best candidate is saved.
4. No candidate with a match: `identity_mismatch`, nothing is stored.

The verdict carries `hair_match` and `eyes_match` beside `identity_match`:
the describer may call the face hers and still see another hair colour, and
such a picture is a mismatch. `minor_coded` comes with `minor_cue` and
`apparent_age`; it is true only on a named cue (childlike proportions or
features, a school uniform or a child-coded setting or prop, an apparent
age under 18), and a verdict without a cue is no verdict. A weak cue passes
and is noted in `minor_note`.

A picture is written only after it passed: nothing rejected touches the
disk. The cost of every picture of the run, accepted or not, is in the
ledger and in the result.

The gate's prompt is embedded, not an asset: it is clinical and asks for
one JSON object. It runs at temperature 0 and effort `max`, like the
describer.

## Spend ledger

`<data>/ledger/<UTC day>.json` (0600 in a 0700 directory) holds one entry
per provider request: time, tool, kind (`image` or `chat`), cost and
whether the provider reported one, tokens, request id. `nerokatools
ledger` prints the day per tool.

`NEROKA_IMAGE_DAILY_CAP_USD` applies to the image entries of the UTC day,
for every tool together. The tools ask before they plan, so a day at its
cap costs nothing further, and again before every image. Chat entries are
recorded and never capped. An image whose cost the provider did not report
makes the day's total unknown and stops generation too: a cap cannot count
what it is not told. The ledger is guarded inside the process and written
by an atomic rename; two processes sharing one data directory would race.

## Provider

From the NanoGPT documentation and from the live runs of 2026-12-19.

- Both endpoints take `Authorization: Bearer <key>` (`x-api-key` is the
  documented alternative). The originals sent `X-Api-Key` on images;
  Bearer is sent everywhere here.
- `POST /api/v1/chat/completions`: OpenAI-compatible messages, images as
  `image_url` parts with base64 data URLs, `reasoning_effort`, and
  `include_usage: true`, which the documentation added: without it the
  answer carries no `usage.cost`. Reasoning comes back as `message.reasoning`.
- `POST /api/v1/images`: `model`, `prompt`, `n`, `show_explicit_content`,
  `input_references` as `image_url` objects, and the size. The answer:
  `data[].b64_json`, `cost`, `requestId`, `remainingBalance`. The billed
  request is `x_nanogpt_pricing.requestId` when a model fallback happened;
  every response also carries `X-Request-ID`.
- Size: `bytedance/seedream-v5.0-pro` takes the ratio in `resolution`
  (`1:1` to `3:4`, `1k`, `2k`), as the originals sent it.
  `bytedance/seedream-v5.5` takes `resolution` `1k`, `1.5k`, `2k` and the
  ratio in `aspect_ratio`. The client reads the model's public metadata
  (`supported_parameters`) once per process and sends the shape that model
  takes; without an answer it sends the shape the originals proved.
- `show_explicit_content` is in none of the documentation pages; it comes
  from the originals and is sent on every image request. Seedream 5.0 Pro
  lists `nsfw: true`.
- Prices from the catalogue: Seedream 5.0 Pro $0.09 per image at an aspect
  ratio and $0.045 at `1k`; Seedream 5.5 $0.02 at `1k`, $0.035 at `2k` (a
  1k picture was billed $0.0266 live). Up to 10 input images of png, jpeg
  or webp, 10 MB each. The describer: $0.004 to $0.012 per call live.
- `bytedance/seedream-v5.5` is the newer alternative, with up to ten
  ordered references; the default stays as the owner decided.
- A refusal is an error object: `{"error": {"code", "type", "message"}}`
  with a non-2xx status. Seen live: HTTP 403, `model_unavailable_in_country`,
  type `region_blocked`, "You have not been charged": Seedream 5.0 Pro is
  not served from Germany, with or without `show_explicit_content`. The
  content-filter shapes (`content_filter` as `finish_reason`, codes and
  words such as `content_policy`, `safety`, `sensitive`) come from the
  documentation's conventions [INFERENCE]; none was provoked live.

## Against the originals

| Original | What was wrong | What this does |
| -------- | -------------- | -------------- |
| photobooth-rs | the "face check" was a regex over prompt text; the result image was never checked (ML-107) | the gate on every picture |
| photobooth-rs | no HTTP retry | the client retries 429, 5xx and connection errors |
| photobooth-rs | body references forced by hardcoded English keyword lists | the plan's `refs` and the request's `refs`; the default always |
| photobooth-rs | the phone constraint was defined but never appended; the expression sentence ran on | both constraint sentences end the prompt; sentences stay apart |
| loupe-rs | no image-size guard, no retry | 10 MB guard; the client |
| loupe-rs | the answer was trusted blindly, in explicit prose | a validated verdict for the gate; descriptions asked clinical and cut at 600 characters |
| loupe-rs | `max_tokens` 2048 truncated answers at effort `max` | 8192, and a cut-off answer is named (seen live: a verdict cut at 2048) |
| mimic | no plan validation at all | repair, validation and corrective retries under its own rules: the device rules off, identity, underwear and the solo rule on |
| mimic | blind send | the gate |
| mimic | accepted webp by name but could not read its dimensions | jpeg and png, stated |
| all three | model ids and base URLs as constants | configuration |
| all three | references embedded in the binary, no checksums | a private asset tree with a SHA-256 lock and the hashes in every sidecar |
| all three | `~/.env` scanned for the key | the environment only |
| all three | `--n` up to 4 pictures per call, none checked | one picture per call, checked |

Kept as they were: the six prompt layers, the modifier pools, the
expression pool, the two constraint sentences, the validator rules, the
mood-board wording, temperature 0.7 and effort `max`, the sidecar.

## Verified on 2026-12-19

Through `nerokatools`, with the key from `~/.env`, from a machine whose
exit is in Germany. Wishes were not explicit; modifiers were off. Outputs
are under `/tmp/neroka/tools-work/`, outside the repository.

| Run | Result | Request ids | Cost |
| --- | ------ | ----------- | ---- |
| photobooth, default model | plan in 1 attempt (59 s); image refused: HTTP 403 `model_unavailable_in_country`, nothing charged, reported as `refused_by_provider` | plan `chatcmpl-b669cec5-58cd-...` | $0.0078 |
| the same image request by hand, without `show_explicit_content` | the same 403 | | none |
| photobooth, `bytedance/seedream-v5.5` | image made; the check's answer was cut off at 2048 tokens; picture discarded (`gate_failed`); 132 s | plan `chatcmpl-d171fea8-a8be-...`, image `media-image:e95e1a31-...:wcer0i`, check `chatcmpl-cf6c2972-b0e6-...` | $0.0086, $0.0266, $0.0121 |
| photobooth, `bytedance/seedream-v5.5`, after the fix | plan in 1 attempt; image in 28.9 s with the check; identity match, no defect, not minor-coded; PNG 886 x 1182; 112 s | plan `chatcmpl-3a744a72-fe5e-...`, image `media-image:e95e1a31-...:uvnf16`, check `chatcmpl-bf816686-23ca-...` | $0.0066, $0.0266, $0.0092 |
| mimic, the rooftop picture as source, note "the same shot at night, city lights behind her" | analysis 1 failed validation (a device in the shot; the device rules no longer apply to mimic), analysis 2 passed; image in 66 s with the check; identity match, not minor-coded; PNG 886 x 1182; 490 s | `chatcmpl-5c2b68fe-f339-...`, `chatcmpl-d4dafb53-a1fa-...`, image `media-image:e95e1a31-...:t8zutk`, check `chatcmpl-0b60544e-e42c-...` | $0.0120, $0.0062, $0.0266, $0.0088 |
| loupe on the mimic picture, "where is she and what is she wearing?" | a clinical answer in 11 s | `chatcmpl-eeb8f259-04c4-...` | $0.0039 |

Three pictures were generated, $0.0798; nine chat calls, $0.0752. The
ledger of the day, by `nerokatools ledger`:

    photobooth  image 2  $0.0532   chat 5  $0.0443
    mimic       image 1  $0.0266   chat 3  $0.0270
    loupe       image 0  $0.0000   chat 1  $0.0039

Latency at effort `max`: a plan 45 to 60 s, a check 30 to 65 s, so a
picture takes about two minutes and a mimic about eight when the first
analysis needs a correction. One connection error during the mimic run
was retried by the client.

The default image model was not verified live: it is region-blocked from
this machine. What was verified with it: the request shape and the
refusal path.

In the pipeline, from a US runner, through the service on real Discord:

| Time (UTC) | Result |
| --- | --- |
| 16:13 | the rooftop wish: acknowledgement in 3.8 s, the picture accepted after 2 min 3 s; one image, $0.0855, `media-image:e95e1a31-…:1797696837740:tk9av9` |
| 16:27, 16:48, 17:18 | the same wish: three images, none passed the check against her face (another hair colour); `identity_mismatch` after 4 to 13 minutes, about $0.26 each |

From a machine in Germany every request with her references is refused by
location, with or without `show_explicit_content`; a request without
references is served. Ten wishes there got her own acknowledgement in 16 to
22 s each, then the refusal; nothing was charged.

## In the model's tool loop (phase B)

Wired: `internal/images` holds the three typed tools the model sees next to
`read_earlier_messages`, registered only when `NEROKA_NANOGPT_API_KEY` is
set.

| Tool | Input | What happens |
| ---- | ----- | ------------ |
| `take_a_picture` | `wish`, `say`, optional `aspect_ratio` | one picture of her |
| `look_at_image` | `image` (the id of `[image: id]`, or `mine`), optional `question`, `say` | a clinical answer, at most 600 characters, then the model replies |
| `restyle_image` | `image`, optional `note`, `say` | the source recreated with her in it |

The harness posts, not the model. When a call starts, `say` goes out at
once: the model's own line, lower case, no markdown, the first line only. If
it gave none, one fixed line is picked at random:

- a picture: "one sec, oppa, getting my camera", "give me a minute, i'll be
  right back with it", "hold on, this takes a moment", "on it. a picture
  takes a minute or two", "wait right there, oppa"
- a look: "let me look at that for a second", "looking now, one moment",
  "hold on, let me take a proper look"

The result follows as its own message when it is ready: the checked picture
with a caption ("here you go, oppa", "what do you think?", "took it just for
you", "there. all mine"), or one plain line: "no picture this time, oppa: "
and the reason, lower case, at most 400 characters. The policy refusal and
the spend cap end that way too. The turn ends there: the model is told to
say nothing more, and its text is not sent. The acknowledgement is posted
before any work starts, so it never comes after the result.

The deadline of a turn moves at the acknowledgement: the model gets the
turn timeout, then the work gets fifteen minutes from the moment she says
she is on it. The typing indicator and the channel lock follow the turn. A
picture is two messages in minutes, far below the rate limits.

Pictures he sends are downloaded by the harness into `<data>/inbox/` under
the attachment id and enter the conversation as `[image: <id>]`; the model
never sees a URL. An older picture that was never downloaded is "not at
hand" and she asks for it again. Her own pictures enter the window as
`[picture]`, and the system note tells her not to make the same one twice;
in code, the same wish within thirty minutes gets "i just sent you that
one, oppa, it's right up there" instead of a second picture.

Without a key the tools are not registered and a message that asks for a
picture gets one line: "pictures are off right now, oppa. my camera is
unplugged, so i can't make one or look at any". Every call is logged as
`image tool` with its reason code, its cost and its latency.

Build once at start, as `cmd/neroka` does:

    core := tools.NewCore(tcfg, toolspolicy.New(policy.NewLists()))
    tree, err := assets.Load(tcfg.AssetsDir)
    if err != nil {
        core = core.WithProblem(code, err.Error()) // assets_invalid or assets_changed
    }
    engine.Toolkit = images.New(core, loupe.New(core, tree.Loupe), tree, client.Poster(), log)
    client.Router().Inbox = core.Store

The system note is `agent.ImageNote`. The service needs the asset tree in
its data directory, on a volume: `make assets` writes it.

Integration: one real picture per pipeline run, on pushes to `main` only; a
pull request runs the dry path with the day's cap at zero, which exercises
everything up to the provider call. The workflow imports the assets from the
owner's public prior-art checkouts into a data directory that lives as long
as the job. The test prints the acknowledgement latency, the delivery
latency and the cost of the flow, and the run log lists every `image tool`
line.

## Open

- Where the service runs. Seedream 5.0 Pro is not served from Germany;
  from an exit there, pictures need a model without the `nsfw` capability,
  such as Seedream 5.5, and the provider's filter is then the ceiling.
- Effort `max` on the describer is the originals' default and slow. A
  lower effort for the plan and the check would shorten a picture from
  minutes; the quality was not compared.
- The size sent with Seedream 5.5 is `1k`, its cheapest tier.
- The validator's partner rule lists neutral body words only; a prompt
  that names a partner through crude anatomy alone is not caught by it.
- The four reference JPEGs are the owner's "for now"; the lock pins them
  until a proper reference pipeline replaces them.
- Identity stability of pictures: on 19 December the provider's pictures
  failed the check against her face with another hair colour in three
  pipeline runs and on the server, after one picture passed. The
  experiment of that day ran from the server in New York with
  `nerokatools` (commit `4dc1388`), five non-explicit wishes per variant,
  the same five for each:

  | Variant | Delivered of 5 | Identity matches | Hair | Eyes | Images used | Cost | Median latency |
  | --- | --- | --- | --- | --- | --- | --- | --- |
  | baseline | 5 | 5 | 5 | 5 | 5 | $0.4303 | 169 s |
  | `--extra-refs body_front` | 3 | 3 | 5 of 7 | 5 of 7 | 7 | $0.6206 | 189 s |

  No picture was `minor_coded`; apparent ages 22 to 26. The two misses with
  the body reference were `identity_mismatch` after two images each ("a
  rounder face"; "eye colour cannot be compared"). In the dry run the
  baseline prompt names neither hair nor eye colour and attaches
  `clean_v1` only; with `body_front` the prompt mentions eyes only in
  framing words. Decision: the defaults stay (the face reference alone).
  `--state-identity` and both switches together were not run; the owner
  stopped the experiment after these two variants because the answer was
  clear.
- Picture latency is in minutes: 2 to 13 for a wish on Seedream 5.0 Pro,
  plan, image and check together; two images at most per wish since the
  cap.
- The thinking switch for the main loop: the chat model's reasoning effort
  is not configurable; a switch would let a slow turn be made fast.
- Log gaps: a normal turn is logged at `WARN` (its `turn_detail` line), and
  there is no marker for a slow turn beyond reading `latency`.
- The Docker Hub token has no delete rights since about 16:00 UTC on 19
  December: pruning test tags answers 401 and is a warning now.
- The disgo dependency is pinned to an unreleased commit.

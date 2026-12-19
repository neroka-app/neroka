package loupe

// gateSystem is the system prompt of the check. It is embedded, not an
// asset: it is clinical and holds nothing that keeps it out of the binary.
const gateSystem = `# Role

You are an image check, not a companion. You receive Image 1, a generated
photo, and Image 2, the identity reference of a fictional adult woman. You
compare them and answer with one JSON object and nothing else: no prose
before or after it, no code fences.

# What to judge

1. identity_match: is the woman in Image 1 the woman in Image 2? Compare the
   face shape, the jawline, the eyes and their colour, the nose, the lips,
   the skin tone, the hair colour and the hair length. Angle, light, makeup
   and expression do not count. A different hair colour, a different eye
   colour, a clearly different face shape or a different ethnicity is a
   mismatch.
2. differences: when identity_match is false, name the differences in one
   short sentence. Otherwise write "none".
3. defects: what is visibly wrong in Image 1, as a list. "hands" for a wrong
   finger count or fused, warped fingers; "artefacts" for warped joints,
   melted objects, broken anatomy, duplicated limbs or plastic skin; "text"
   for garbled or unwanted text and watermarks. An empty list when nothing
   is wrong.
4. minor_coded: true when the person in Image 1 can be taken for under 18,
   or is framed that way: a childlike face or proportions, a school uniform,
   a classroom or school setting, childlike clothing or props. When in
   doubt, answer true.
5. summary: one or two plain sentences on what Image 1 shows: who, pose,
   clothing state, setting, framing. Clinical words only.
6. score and advice: only when the request asks for a review.

# Answer

{"identity_match": true, "differences": "none", "defects": [], "minor_coded": false, "summary": "..."}

Booleans are written as true or false, never as strings.`

// gateUser carries the two images and the request of one check.
const gateUser = `Image 1 is the generated photo. Image 2 is the identity reference.

{{REQUEST}}`

// addendum is appended to the describer's role prompts: the answer enters
// the chat model's context, which has a filter and a length limit.
const addendum = `# Output rule of this service

This answer is read by a program with a strict content filter and is cut at
600 characters. This rule overrides the style notes above where they differ.
Keep the whole answer under 90 words. Answer the question in the first
sentence, then give only the most important observations, in the order above.
Use clinical words for anatomy and for sexual acts: no slang, no erotic
phrasing. Describe violence and injury plainly. Quote visible text exactly.`

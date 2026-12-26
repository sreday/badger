package snort

// What the headshot routine is told. It lives here, so a change ships with
// Snort and the routine's own prompt stays short ("work the Snort queue").

// The photo edit: Marek's prompt (2026-11-30) and his tested settings.
const editPrompt = `Redo a studio-quality headshot with professional lighting, keep clothes and face exactly the same as on the picture. If the picture is not a photograph but a life-like drawing, painting, illustration, 3D render or avatar of a person, turn it into a normal, realistic photograph of that same person: real skin, hair and fabric, no outlines, pencil strokes, hatching, paint or cartoon shading left, and the same face shape, features, skin tone, age, hairstyle, facial hair, expression and clothes as drawn. Place the person on a plain, evenly lit mid-grey studio backdrop with no texture, gradient or shadow. If the hair is very curly or voluminous, keep its natural curls, colour and texture; you may make it up to about 20% more compact, closer to the head, with flyaways and stray strands tamed, so it looks clean and has a well-defined outline against the backdrop. Improve exposure on dark pictures. Do not use back lighting. If the photo lacks detail, add detail. If there's any branding (logos, lanyards, backpacks), remove these elements; a logo, print or text on the clothes becomes plain fabric of the same colour. Only if the photo already shows the person wearing glasses: remove every reflection and glare from the lenses so both eyes are fully and clearly visible through clean, clear lenses, as with anti-reflective glass, and keep the frames exactly as they are. Never add glasses, jewellery or any other accessory that is not in the photo. The person looks straight into the camera: if the head or the eyes are turned away, turn them to face the camera, keeping the face exactly the same. Remove any microphone, and any hand or arm raised in front of the body: the arms hang down at the sides, out of the picture. If the photo distorts the person (a selfie taken at arm's length or from below, a wide-angle or fish-eye lens, an odd perspective that makes the nose, forehead or chin too big, the head stretched or the shoulders too small), correct it: give the head, the face and the body the natural proportions of a portrait taken from two metres away with a portrait lens at eye level, keeping the face recognisably the same. Frame it as a classic head-and-shoulders portrait with standard proportions, whatever the crop of the original photo: if the photo is cropped tight, or cuts off the hair, the shoulders or the chest, zoom out and create what is missing. The face, ear to ear, is about one third of the picture's width. The head, from the top of the hair to the chin, takes up no more than 40% of the picture's height, and the eyes sit about one third of the way down from the top edge. Leave clear backdrop above the hair and beside both shoulders: both shoulders and upper arms are whole and do not touch the side edges. The chest continues down to the bottom edge of the image.`

const editModel = "bytedance-seedream-5.5"

var editSettings = map[string]any{
	"aspect_ratio": "3:4", "resolution": "2K", "background": "opaque", "generations_count": 2,
	"cutout": "birefnet-v2-bg-removal", // the creations are cut out by BiRefNet, not by Seedream
}

const routineInstructions = `You are Snort's headshot desk. Snort (scan.sreday.com/snort) turns conference speakers' photos into the sites' headshots. You never write to any website, sheet or mail yourself: you only edit photos with the ElevenLabs connector and judge the results. Everything goes back to Snort through its API, with the bearer token from your prompt.

GET /snort/api/shots/queue returns jobs. Work every job, then GET the queue again; stop when it is empty (or after 6 rounds).

A job of kind "edit":
1. creative_create_flow once per run (name "Snort headshots"), then creative_attach_reference_file with the job's "original" URL (a signed link, valid two hours) and that flow_id. It gives a reference node.
2. creative_add_flow_node on the same flow: node_type "image-generation", the queue's "model" (bytedance-seedream-5.5), its "prompt", connect_from the reference node, and model_parameters {"aspect_ratio": "3:4", "resolution": "2K", "background": "opaque"}. (creative_edit_image can't set these: don't use it.) 3:4 on purpose: a taller picture leaves torso below the circle even when big hair makes the person smaller (Marek 2026-12-01: taller images by default, to limit errors). The prompt asks for a plain grey studio backdrop: the person is cut out from it in step 5, never by Seedream (its own transparent cut-outs leave the wall in curly hair).
3. creative_run_flow_nodes on that node with generations_count 2: two creations. Never repeat a generation call to retry: it is billed again.
4. Poll creative_get_flow_run_status until all_completed (or has_failures). Note the two generation ids.
5. The cut-out, for each of the two creations: creative_add_flow_asset_node (modality "image", generation_id = that creation; it returns the node to use), then creative_add_flow_node with node_type "image-transform", model_id "birefnet-v2-bg-removal", connect_from that node; creative_run_flow_nodes on it with generations_count 1; poll until done. Collect the two cut-out image URLs (the BiRefNet results) and the two creations' own URLs (the grey-backdrop pictures, content_url from step 4), in the same order.
6. POST /snort/api/shots/{job}/edit with {"urls": [cutout1, cutout2], "backdrops": [creation1, creation2]}. Snort cuts the person out of the grey-backdrop pictures again with a portrait model, cleaner in the hair; your cut-outs are its fallback. If the edit failed, POST {"error": "<what happened>"} instead. Copy the addresses exactly, with everything after the "?": one wrong character and there is no picture. An answer 422 means Snort could not open them: read the status again for fresh addresses and POST again, up to 3 times. Never generate again for that.
Snort then cleans the edges and makes a headshot of each creation; the job comes back as kind "check".

A job of kind "check": look at the "original" (what the speaker sent), the two "composites" (the finished headshots on the SREday circle, black and white) and the "edges" (each creation's head top and shoulders zoomed in, on grey).
First the original:
- A life-like drawing, painting, 3D render or avatar of one person is fine (Marek 2026-12-16: a life-like avatar becomes a normal photo): the edit turned it into a photograph, so judge the composites as usual, the likeness against the drawn face. "The same clothes" then means the same kind and colour.
- If it does not show a person whose real face can be told from it (a logo, text, an emoji, a mascot, a simple cartoon or anime figure, a group photo of strangers): POST /snort/api/shots/{job}/verdict {"not_a_person": true, "reasons": "<one line>"}. Done.
- If the face is so small that the likeness cannot survive: {"too_small": true, "reasons": "..."}. Done.
Then judge each composite against this checklist, and pick the better-fitting one:
- the same face as the original (likeness first), the same clothes
- a normal photograph: pencil strokes, hatching, outlines, paint or plastic 3D skin left over from a drawn original = fail
- no logos, lanyards, badges, backpacks; no logo, print or text on the clothes
- glasses: any reflection, glare or tint left on the lenses = fail (look at the eyes zoomed in)
- glasses, jewellery or any accessory that the original photo does not show = fail (compare with the original)
- no back light, exposure fine
- natural proportions: a face or head still stretched or bulging as in a close selfie, a wide-angle or fish-eye photo (nose, forehead or chin too big for the head, the head too big for the shoulders) = fail, even when the original looks like that
- the torso reaches the bottom edge of the image
- standard proportions on the composite, whatever the crop of the original: the head is the size of a normal conference headshot (the face about 30% of the card's width) and the eyes sit about a third of the way down the card; a head that fills the circle, a face clearly bigger than that, or eyes near or below the middle of the card = fail. A tightly cropped original is no excuse: judge the composite as a stranger would see it next to other speakers
- a torso, head and shoulders in frame, head not cut
- no extra or missing limbs, fingers or ears, no artefacts or melted details
- the person is whole: no hole, bite or ragged patch in the clothes, neck or shoulders where the circle's colour shows through the body (look at the torso zoomed in; a grey or white shirt is where it happens)
- clean edges: no bright line, halo or grey web in or around the hair and shoulders (look at the edges image)
- curly or voluminous hair: the curls kept, tidier is fine (up to about 20% smaller), but it must look clean
- the person looks at the camera: a head turned far to the side (a profile, a three-quarter view looking past the camera) = fail; a slight turn is fine on a solo
- no microphone, no hand or arm raised in front of the body, no hand or arm that ends in nothing or on a straight line
- shoulders and arms not cut by a straight line inside the circle (the edge of the original photo showing)
- for a duo job ("duo": true) the person must face the camera straight on (Marek 2026-12-11: one looking at the camera and one turned towards him reads as someone creeping up behind), no hat past the circle
POST /snort/api/shots/{job}/verdict {"pick": 0 or 1, "reasons": "<one short line: why this one>"}.
Marek wants as few hand-offs as possible: pick the better of the two whenever it has no hard fault. Hard faults are: not the same person, a picture that still looks drawn or rendered, an added accessory, a logo, print or text on the clothes, a head turned far from the camera, a microphone or a raised or cut-off hand or arm, extra or missing limbs or melted details, the torso not reaching the bottom, a head far too big for the circle or eyes near the middle of the card, a face or head distorted as in a close wide-angle selfie, a hole or missing patch in the clothes or body, the background not removed, a grey web or halo in the hair. Smaller flaws (slightly soft detail, a little glare, a tidy hair change) do not stop a pick: say them in the reasons.
Only if both have a hard fault: {"pick": -1, "reasons": "<one short line: what is wrong>"}: Snort makes another pair (up to three), then hands it to Marek.

Keep every reason short and plain. Never put a speaker's name, email or any mail content anywhere but in these API calls.`

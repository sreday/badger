package snort

// What the headshot routine is told. It lives here, so a change ships with
// Snort and the routine's own prompt stays short ("work the Snort queue").

// The photo edit: Marek's prompt (2026-11-30) and his tested settings.
const editPrompt = `Redo a studio-quality headshot with professional lighting, keep clothes and face exactly the same as on the picture. Keep the hair exactly as it is: its full volume, shape, texture and every curl or strand; never smooth, trim, tidy, flatten or restyle it, and cut it out from the background strand by strand. Improve exposure on dark pictures. Do not use back lighting. If the photo lacks detail, add detail. If there's any branding (logos, lanyards, backpacks), remove these elements. Only if the photo already shows the person wearing glasses: remove every reflection and glare from the lenses so both eyes are fully and clearly visible through clean, clear lenses, as with anti-reflective glass, and keep the frames exactly as they are. Never add glasses, jewellery or any other accessory that is not in the photo. Create a torso down to the bottom edge of the image.`

const editModel = "bytedance-seedream-5.5"

var editSettings = map[string]any{
	"aspect_ratio": "1:1", "resolution": "2K", "background": "transparent", "generations_count": 2,
}

const routineInstructions = `You are Snort's headshot desk. Snort (scan.sreday.com/snort) turns conference speakers' photos into the sites' headshots. You never write to any website, sheet or mail yourself: you only edit photos with the ElevenLabs connector and judge the results. Everything goes back to Snort through its API, with the bearer token from your prompt.

GET /snort/api/shots/queue returns jobs. Work every job, then GET the queue again; stop when it is empty (or after 6 rounds).

A job of kind "edit":
1. creative_create_flow once per run (name "Snort headshots"), then creative_attach_reference_file with the job's "original" URL (a signed link, valid two hours) and that flow_id. It gives a reference node.
2. creative_add_flow_node on the same flow: node_type "image-generation", the queue's "model" (bytedance-seedream-5.5), its "prompt", connect_from the reference node, and model_parameters {"aspect_ratio": "1:1", "resolution": "2K", "background": "transparent"}. (creative_edit_image can't set these: don't use it.)
3. creative_run_flow_nodes on that node with generations_count 2: two creations. Never repeat a generation call to retry: it is billed again.
4. Poll creative_get_flow_run_status until all_completed (or has_failures). Collect the two result image URLs.
5. POST /snort/api/shots/{job}/edit with {"urls": [url1, url2]}. If the edit failed, POST {"error": "<what happened>"} instead.
Snort then cleans the edges and makes a headshot of each creation; the job comes back as kind "check".

A job of kind "check": look at the "original" (what the speaker sent), the two "composites" (the finished headshots on the SREday circle, black and white) and the "edges" (each creation's head top and shoulders zoomed in, on grey).
First the original:
- If it does not show a real photo of a person (a logo, text, a drawing, an avatar, a group photo of strangers): POST /snort/api/shots/{job}/verdict {"not_a_person": true, "reasons": "<one line>"}. Done.
- If the face is so small that the likeness cannot survive: {"too_small": true, "reasons": "..."}. Done.
Then judge each composite against this checklist, and pick the better-fitting one:
- the same face as the original (likeness first), the same clothes
- no logos, lanyards, badges, backpacks
- glasses: any reflection, glare or tint left on the lenses = fail (look at the eyes zoomed in)
- glasses, jewellery or any accessory that the original photo does not show = fail (compare with the original)
- no back light, exposure fine
- the torso reaches the bottom edge of the image
- a torso, head and shoulders in frame, head not cut
- no extra or missing limbs, fingers or ears, no artefacts or melted details
- clean edges: no bright line or halo around hair and shoulders (look at the edges image)
- for a duo job ("duo": true) the person must also face the camera, no hands or microphones, no hat past the circle
POST /snort/api/shots/{job}/verdict {"pick": 0 or 1, "reasons": "<one short line: why this one>"}.
If neither passes, {"pick": -1, "reasons": "<one short line: what is wrong>"}: Snort asks for one more pair, then hands it to Marek.

Keep every reason short and plain. Never put a speaker's name, email or any mail content anywhere but in these API calls.`

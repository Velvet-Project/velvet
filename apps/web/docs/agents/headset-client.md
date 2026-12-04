# Headset client check

`apps/web/scripts/headset-client.mjs` acts like a VR player and prints `ok` or `FAIL` per step.
It only reads: it never writes favorites, ratings or events.

- `deovr`: posts the login form, walks the library, opens scenes, checks `is3d`, screen type
  and stereo mode, and probes media with a byte range.
- `heresphere`: signs in at `/auth`, walks the library and the scan, opens scenes, checks
  projection and stereo, and probes media.

```sh
HEADSET_CODE=<device code> node apps/web/scripts/headset-client.mjs \
  --url https://<host> --mode heresphere --user <name> [--scenes N]
```

Get the code from Settings → Devices, using the "VR players only" option. It is read from the
environment only, and the output never includes it.

Exit codes: `0` all steps passed, `1` a step failed, `2` a bad or missing argument.

CI runs the same checks against a fixture server through
`scripts/__tests__/headset-client.test.js`.

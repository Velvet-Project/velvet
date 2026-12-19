// Run on the Compose host. Keep audio off disk and inside the chosen deployment.
import { spawnSync } from "node:child_process";
import { writeFileSync } from "node:fs";
import { pathToFileURL } from "node:url";

const usage =
  "Usage: node generate-subtitles.mjs /media/path/to/video.mp4 MODEL output.vtt [en]";
const maxTrack = 2 * 1024 * 1024;
const maxAudio = 64 * 1024 * 1024;

function compose(args, input, maxBuffer, seconds) {
  const result = spawnSync("docker", ["compose", "exec", "-T", ...args], {
    input,
    maxBuffer,
    timeout: seconds * 1000,
  });
  if (result.status !== 0 || !result.stdout?.length) {
    throw new Error(
      args[0] === "speaches"
        ? "Speaches failed. Check service health, model availability and transcription limits."
        : "Audio extraction failed. Check the media path, audio stream and 64 MiB audio limit.",
    );
  }
  return result.stdout;
}

export function transcribe(
  [source, model, output, language, ...extra],
  run = compose,
) {
  if (
    !source?.startsWith("/") ||
    !model ||
    !output?.endsWith(".vtt") ||
    (language !== undefined && !/^[a-z]{2}$/.test(language)) ||
    extra.length
  ) {
    throw new Error(usage);
  }
  const audio = run(
    [
      "velvet-server",
      "/opt/velvet-media/bin/ffmpeg",
      "-nostdin",
      "-v",
      "error",
      "-protocol_whitelist",
      "file,pipe",
      "-i",
      source,
      "-map",
      "0:a:0",
      "-ac",
      "1",
      "-ar",
      "16000",
      "-c:a",
      "libmp3lame",
      "-b:a",
      "48k",
      "-f",
      "mp3",
      "pipe:1",
    ],
    undefined,
    maxAudio,
    1800,
  );
  const track = run(
    [
      "speaches",
      "curl",
      "--fail",
      "--silent",
      "--show-error",
      "--max-time",
      "7200",
      "-F",
      "file=@-;filename=audio.mp3;type=audio/mpeg",
      "--form-string",
      "model=" + model,
      "--form-string",
      "response_format=vtt",
      ...(language ? ["--form-string", "language=" + language] : []),
      "http://127.0.0.1:8000/v1/audio/transcriptions",
    ],
    audio,
    maxTrack,
    7230,
  );
  const text = track.toString("utf8");
  if (
    track.length > maxTrack ||
    !/^\uFEFF?WEBVTT(?:[ \t]|\r?\n)/.test(text) ||
    !text.includes(" --> ")
  ) {
    throw new Error("No usable WebVTT cues returned. No track was saved.");
  }
  writeFileSync(output, track, { flag: "wx", mode: 0o600 });
}

if (
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href
) {
  try {
    transcribe(process.argv.slice(2));
    console.log(
      "Review the WebVTT file and attach it under Local subtitles in the scene editor.",
    );
  } catch (error) {
    console.error(
      error.code === "EEXIST" ? "Choose a new output file." : error.message,
    );
    process.exitCode = 1;
  }
}

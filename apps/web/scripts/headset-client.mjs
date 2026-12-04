#!/usr/bin/env node
// Checks a headset route like the app would; exits 1 on any failed step.
import { parseHeadsetArgs, runHeadsetCheck } from './headset-client.js';

let options;
try {
  options = parseHeadsetArgs(process.argv.slice(2), process.env);
} catch (error) {
  console.error(error.message);
  process.exit(2);
}
const report = await runHeadsetCheck(options);
for (const step of report.steps)
  console.log(`${step.ok ? 'ok  ' : 'FAIL'} ${step.name} ${step.detail}`);
process.exit(report.ok ? 0 : 1);

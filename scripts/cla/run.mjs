// Run from a trusted copy only. Never install an App key in fork CI.
import { github, reconcile } from './check.mjs';
import { openRecords, verifyAgreement } from './records.mjs';

const [command = '--check', id, reference, ...extra] = process.argv.slice(2);
const approve = command === '--approve-organization';
const publish = command === '--publish';
if (extra.length || (approve ? !reference : id || (!publish && command !== '--check')))
  throw new Error('Expected --check, --publish or --approve-organization <account ID> <private reference>');
if (process.env.GITHUB_ACTIONS) throw new Error('Use the private operator host');
verifyAgreement();
const store = openRecords(process.env.CLA_DATA_DIR, { readOnly: !publish && !approve });
try {
  if (approve) {
    store.approve(Number(id), reference);
  } else {
    const result = await reconcile({ api: github(process.env.VELVET_CLA_APP_TOKEN), store, publish });
    console.log(JSON.stringify(result));
    if (result.error) process.exitCode = 1;
  }
} finally {
  store.close();
}

// Verifies that the deployable artifact exists. Run after `npm run build`.
import { accessSync, constants } from 'node:fs';

const dist = new URL('../dist/', import.meta.url);
for (const file of ['backend', 'server.mjs', 'service.mjs']) {
  accessSync(new URL(file, dist), constants.F_OK);
}
console.log('Build artifacts present: dist/backend, dist/server.mjs, dist/service.mjs');

import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import service from './service.mjs';

// Bridge between the Composer service node and the Go server, which is the app
// itself. The Go binary binds the service's port on every interface; the port
// and the platform database arrive through the service declaration.
const { db } = service.load();
const port = service.port();

// The Go server currently only speaks MySQL (GORM), which the platform does not
// provide, so it runs in its own bypass mode: it starts and serves its
// authentication and signaling endpoints without a database.
const child = spawn(fileURLToPath(new URL('./backend', import.meta.url)), {
  env: {
    ...process.env,
    PORT: String(port),
    API_URL: `0.0.0.0:${port}`,
    BYPASS_DB: 'true',
    DATABASE_URL: db.url,
  },
  stdio: 'inherit',
});

child.on('exit', (code, signal) => {
  process.exit(code ?? 1);
});

for (const signal of ['SIGTERM', 'SIGINT']) {
  process.on(signal, () => {
    child.kill(signal);
  });
}

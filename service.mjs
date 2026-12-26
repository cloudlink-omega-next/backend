import { compute, rawPostgres } from '@prisma/composer-prisma-cloud';
import node from '@prisma/composer/node';

// The app's single service. The build output (dist/) contains the Go server
// binary plus the small Node wrapper in dist/server.mjs that starts it, so the
// declaration is imported by runtime code and must live in the build output.
export default compute({
  name: 'api',
  deps: { db: rawPostgres() },
  build: node({
    module: import.meta.url,
    dir: './dist',
    entry: './server.mjs',
    dependencies: 'external',
  }),
});

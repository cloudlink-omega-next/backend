import { appRoot } from '@prisma/composer';
import { rawPostgres } from '@prisma/composer-prisma-cloud';
import api from './service.mjs';

// The app root. The name decides which project on Prisma Cloud this deploys to.
export default appRoot('backend', ({ provision }) => {
  const db = provision(rawPostgres({ name: 'db' }));
  provision(api, { deps: { db } });
});

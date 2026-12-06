import { test, expect } from '@playwright/test';
import { OTHER, STRANGER, asIdentity } from '../fixtures/identity';

// Cross-household probes for the maintenance routes of the Deployment page
// (ADR-00018 obligation 5, ADR-00061). The page reads no household's data and
// is an operator's alone, so a verified email with no household (STRANGER) and
// a member of a household (OTHER) are both refused. They run against the shared
// dev-auth server, where OPERATOR and DEV are the operators.
//
// The route-coverage gate reads this file: each probe is one line holding the
// method and the path, and no other path literal may appear here.
const PROBES = [
  { method: 'POST', path: '/operator/settings/maintenance/sweep/run' },
  { method: 'POST', path: '/operator/settings/maintenance/sweep/push-url' },
  { method: 'POST', path: '/operator/settings/maintenance/sweep/push-url/clear' },
];

function refusesEveryProbe() {
  for (const probe of PROBES) {
    test(`${probe.method} ${probe.path} is refused`, async ({ request }) => {
      const res = await request.fetch(probe.path, {
        method: probe.method,
        form: { push_url: 'https://kuma.example/api/push/tenancy' },
        headers: { 'Sec-Fetch-Site': 'same-origin' },
        maxRedirects: 0,
      });
      expect(res.status()).toBe(403);
      expect(await res.text()).not.toMatch(/Maintenance|Run now/);
    });
  }
}

test.describe('a verified email with no household', () => {
  test.use(asIdentity(STRANGER));
  refusesEveryProbe();
});

test.describe('a member of another household', () => {
  test.use(asIdentity(OTHER));
  refusesEveryProbe();
});

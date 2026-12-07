import { test, expect } from '@playwright/test';
import { OTHER, STRANGER, asIdentity } from '../fixtures/identity';

// Cross-household probes for the operator's households routes (ADR-00018
// obligation 5, ADR-00062). The pages list every household and act on any of
// them, so they are an operator's alone: a verified email with no household
// (STRANGER) and a member of a household (OTHER) are both refused, and nothing
// changes. The id 1 stands for any household: the refusal comes before any
// household is looked up.
//
// The route-coverage gate reads this file: each probe is one line holding the
// method and the path, and no other path literal may appear here.
const PROBES = [
  { method: 'GET', path: '/operator/households' },
  { method: 'GET', path: '/operator/households/1' },
  { method: 'POST', path: '/operator/households/1/rename' },
  { method: 'POST', path: '/operator/households/1/note' },
  { method: 'POST', path: '/operator/households/1/suspend' },
  { method: 'POST', path: '/operator/households/1/unsuspend' },
  { method: 'POST', path: '/operator/households/1/delete' },
];

function refusesEveryProbe() {
  for (const probe of PROBES) {
    test(`${probe.method} ${probe.path} is refused`, async ({ request }) => {
      const res = await request.fetch(probe.path, {
        method: probe.method,
        form: probe.method === 'POST' ? { name: 'Hijacked', note: 'hijacked', confirm: 'Dev household' } : undefined,
        headers: { 'Sec-Fetch-Site': 'same-origin' },
        maxRedirects: 0,
      });
      expect(res.status()).toBe(403);
      expect(await res.text()).not.toMatch(/Dev household|Other household|Founder|Last active/);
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

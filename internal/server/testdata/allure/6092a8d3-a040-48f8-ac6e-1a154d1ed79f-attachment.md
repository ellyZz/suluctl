# Instructions

- Following Playwright test failed.
- Explain why, be concise, respect Playwright best practices.
- Provide a snippet of code with the fix, if possible.

# Test info

- Name: pet-update.spec.ts >> Update pet expects name dragon (intentionally failing)
- Location: tests/pet-update.spec.ts:45:1

# Error details

```
Error: Intentional fail: expecting 'dragon', actually returned 'updated'

expect(received).toBe(expected) // Object.is equality

Expected: "dragon"
Received: "updated"
```

# Test source

```ts
  1  | import { expect, test, type APIResponse, type APIRequestContext } from './support/sulu';
  2  | 
  3  | async function updatePet(request: APIRequestContext): Promise<APIResponse> {
  4  |   console.log('PUT /pet');
  5  |   const r = await request.put('/pet', {
  6  |     data: { id: 1, name: 'updated', status: 'available', photoUrls: [] },
  7  |   });
  8  |   console.log(`Response: status=${r.status()}`);
  9  |   return r;
  10 | }
  11 | 
  12 | test('Update pet returns 200', {
  13 |   annotation: { type: 'sulu', description: 'PETSTORE-012' },
  14 | }, async ({ request }) => {
  15 |   expect((await updatePet(request)).status()).toBe(200);
  16 | });
  17 | 
  18 | test('Update pet status available', {
  19 |   annotation: { type: 'sulu', description: 'PETSTORE-013' },
  20 | }, async ({ request }) => {
  21 |   expect((await (await updatePet(request)).json()).status).toBe('available');
  22 | });
  23 | 
  24 | test('Update pet has name', {
  25 |   annotation: { type: 'sulu', description: 'PETSTORE-014' },
  26 | }, async ({ request }) => {
  27 |   const name = (await (await updatePet(request)).json()).name;
  28 |   console.log(`Returned name: ${name}`);
  29 |   expect(name).toBe('updated');
  30 | });
  31 | 
  32 | test('Update pet has id', {
  33 |   annotation: { type: 'sulu', description: 'PETSTORE-015' },
  34 | }, async ({ request }) => {
  35 |   expect(typeof (await (await updatePet(request)).json()).id).toBe('number');
  36 | });
  37 | 
  38 | test('Update pet content-type json', {
  39 |   annotation: { type: 'sulu', description: 'PETSTORE-016' },
  40 | }, async ({ request }) => {
  41 |   const r = await updatePet(request);
  42 |   expect(r.headers()['content-type']).toContain('application/json');
  43 | });
  44 | 
  45 | test('Update pet expects name dragon (intentionally failing)', {
  46 |   annotation: { type: 'sulu', description: 'PETSTORE-017' },
  47 | }, async ({ request }) => {
  48 |   console.log("Asserting name == 'dragon' — this is a deliberate failure");
  49 |   expect(
  50 |     (await (await updatePet(request)).json()).name,
  51 |     "Intentional fail: expecting 'dragon', actually returned 'updated'",
> 52 |   ).toBe('dragon');
     |     ^ Error: Intentional fail: expecting 'dragon', actually returned 'updated'
  53 | });
  54 | 
```
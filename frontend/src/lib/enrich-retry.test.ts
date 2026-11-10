import { describe, expect, it } from 'vitest';
import { canRetryEnrichment } from './enrich-retry';

describe('canRetryEnrichment', () => {
  it('offers a retry for a match the core gave up on', () => {
    expect(canRetryEnrichment({ enrichmentState: 'failed', dotaMatchId: 8912013386 })).toBe(true);
  });

  it('does not offer one while the core is still trying, or once it has succeeded', () => {
    expect(canRetryEnrichment({ enrichmentState: 'pending', dotaMatchId: 1 })).toBe(false);
    expect(canRetryEnrichment({ enrichmentState: 'enriched', dotaMatchId: 1 })).toBe(false);
  });

  it('does not offer one for a recording that was never going to be looked up', () => {
    expect(canRetryEnrichment({ enrichmentState: 'gsi_only', dotaMatchId: null })).toBe(false);
  });

  it('does not offer one without a Dota match id, since there is nothing to look up', () => {
    expect(canRetryEnrichment({ enrichmentState: 'failed', dotaMatchId: null })).toBe(false);
  });
});

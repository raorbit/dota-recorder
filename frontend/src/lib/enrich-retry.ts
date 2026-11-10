// Whether the right-click menu offers "Retry enrichment" for a recording. Pure (React-free) so the
// rule unit-tests in plain Node (see enrich-retry.test.ts); MatchTable.tsx is a thin consumer.
//
// Only a match the core gave up on can be retried: `pending` is still being worked on, `enriched`
// is done, and `gsi_only` rows (manual recordings) were never meant to be looked up. Without a
// Dota match id there is nothing to ask OpenDota for, so the core would refuse the retry anyway.
export function canRetryEnrichment(match: {
  readonly enrichmentState: string;
  readonly dotaMatchId: number | null;
}): boolean {
  return match.enrichmentState === 'failed' && match.dotaMatchId !== null;
}

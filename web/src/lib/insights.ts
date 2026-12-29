import type { InsightSuggestion, LifecycleRule } from '@/services';

/**
 * The lifecycle rule a cold prefix suggests: a transition of the current
 * versions of the prefix to the first tier after the cold period.
 */
export function suggestedRule(s: InsightSuggestion, tier: string): LifecycleRule {
  const name = s.prefix.replace(/\/+$/, '').replace(/[^A-Za-z0-9_-]+/g, '-') || 'root';
  return {
    id: `insights-${name}-to-${tier.toLowerCase()}`.slice(0, 255),
    enabled: true,
    filter: { prefix: s.prefix },
    transitions: [{ days: s.days ?? 30, storageClass: tier }],
  };
}

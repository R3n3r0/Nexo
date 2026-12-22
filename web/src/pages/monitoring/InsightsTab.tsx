import {
  Alert,
  Anchor,
  Badge,
  Button,
  Group,
  Paper,
  Skeleton,
  Stack,
  Table,
  Text,
  Title,
} from '@mantine/core';
import { IconArrowRight, IconRefresh } from '@tabler/icons-react';
import { useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Link, useNavigate } from 'react-router';

import { ErrorAlert } from '@/components/iam/common';
import { formatBytes, formatNumber } from '@/lib/format';
import { suggestedRule } from '@/lib/insights';
import {
  isApiError,
  useServices,
  type InsightActivity,
  type InsightForecast,
  type InsightsReport,
  type InsightSuggestion,
} from '@/services';

/** Query key of the report. */
const insightsKey = ['monitoring', 'insights'] as const;

const dayMs = 86_400_000;

/** Whole days from a date to now (positive in the past). */
function daysSince(iso: string, now: number): number {
  return Math.floor((now - Date.parse(iso)) / dayMs);
}

/** The route of the lifecycle of a bucket. */
function lifecyclePath(bucket: string): string {
  return `/buckets/${encodeURIComponent(bucket)}/lifecycle`;
}

function Learning({ report }: { report: InsightsReport }) {
  const { t, i18n } = useTranslation();
  const now = Date.now();
  const since = report.since;
  const watched = since === undefined ? 0 : daysSince(since, now);
  if (watched >= report.coldAfterDays) return null;
  return (
    <Alert color="blue" variant="light">
      {since === undefined
        ? t('monitoring.insights.learningNone', { count: report.coldAfterDays })
        : t('monitoring.insights.learning', {
            since: new Date(since).toLocaleDateString(i18n.resolvedLanguage),
            count: report.coldAfterDays - watched,
          })}
    </Alert>
  );
}

function SuggestionCard({ s, tiers }: { s: InsightSuggestion; tiers: readonly string[] }) {
  const { t, i18n } = useTranslation();
  const navigate = useNavigate();
  const locale = i18n.resolvedLanguage;
  const now = Date.now();
  const where = `${s.bucket}/${s.prefix}`;
  if (s.kind === 'hot-transition') {
    return (
      <Paper withBorder radius="md" p="md" component="article" aria-label={where}>
        <Stack gap="xs">
          <Group gap="xs">
            <Badge color="orange" variant="light">
              {t('monitoring.insights.kind.hot')}
            </Badge>
            <Text fw={600}>{where}</Text>
          </Group>
          <Text size="sm">
            {t('monitoring.insights.hotText', {
              rule: s.ruleId ?? '',
              tier: s.storageClass ?? '',
              count: s.reads ?? 0,
              reads: formatNumber(s.reads ?? 0, locale),
              bytes: formatBytes(s.readBytes ?? 0, locale),
            })}
          </Text>
          <Text size="sm" c="dimmed">
            {t('monitoring.insights.hotHint')}
          </Text>
          <Group justify="flex-end">
            <Button
              variant="default"
              rightSection={<IconArrowRight size={16} />}
              component={Link}
              to={lifecyclePath(s.bucket)}
            >
              {t('monitoring.insights.openLifecycle')}
            </Button>
          </Group>
        </Stack>
      </Paper>
    );
  }
  const tier = tiers[0];
  return (
    <Paper withBorder radius="md" p="md" component="article" aria-label={where}>
      <Stack gap="xs">
        <Group gap="xs">
          <Badge color="teal" variant="light">
            {t('monitoring.insights.kind.cold')}
          </Badge>
          <Text fw={600}>{where}</Text>
        </Group>
        <Text size="sm">
          {t('monitoring.insights.coldText', {
            size: formatBytes(s.size, locale),
            objects: formatNumber(s.objects, locale),
            count: s.days ?? 30,
          })}
        </Text>
        <Text size="sm" c="dimmed">
          {s.lastRead !== undefined
            ? t('monitoring.insights.lastRead', { count: daysSince(s.lastRead, now) })
            : t('monitoring.insights.neverRead', {
                since:
                  s.watchedSince !== undefined
                    ? new Date(s.watchedSince).toLocaleDateString(locale)
                    : '',
              })}
        </Text>
        {tier === undefined ? (
          <Alert color="gray" variant="light">
            {t('monitoring.insights.noTier')}{' '}
            <Anchor component={Link} to="/cluster">
              {t('monitoring.insights.addTier')}
            </Anchor>
          </Alert>
        ) : (
          <Group justify="space-between" wrap="wrap">
            <Text size="sm">
              {t('monitoring.insights.proposal', { tier, count: s.days ?? 30 })}
            </Text>
            <Button
              rightSection={<IconArrowRight size={16} />}
              onClick={() => {
                void navigate(lifecyclePath(s.bucket), {
                  state: { lifecycleDraft: suggestedRule(s, tier) },
                });
              }}
            >
              {t('monitoring.insights.createRule')}
            </Button>
          </Group>
        )}
      </Stack>
    </Paper>
  );
}

const confidenceColor = { high: 'green', medium: 'yellow', low: 'gray' } as const;

function Forecasts({ forecasts }: { forecasts: readonly InsightForecast[] }) {
  const { t, i18n } = useTranslation();
  const locale = i18n.resolvedLanguage;
  const now = Date.now();
  if (forecasts.length === 0) {
    return (
      <Text size="sm" c="dimmed">
        {t('monitoring.insights.noForecasts')}
      </Text>
    );
  }
  return (
    <Table.ScrollContainer minWidth={640}>
      <Table striped aria-label={t('monitoring.insights.forecasts')}>
        <Table.Thead>
          <Table.Tr>
            <Table.Th>{t('monitoring.insights.col.target')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.used')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.growth')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.reaches')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.confidence')}</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {forecasts.map((f) => {
            const target =
              f.kind === 'capacity' ? t('monitoring.insights.capacity') : (f.bucket ?? '');
            const reaches =
              f.reachesLimitAt === undefined
                ? f.limit === undefined
                  ? t('monitoring.insights.noLimit')
                  : t('monitoring.insights.notWithinYear')
                : t('monitoring.insights.reachesIn', {
                    date: new Date(f.reachesLimitAt).toLocaleDateString(locale),
                    count: Math.max(0, -daysSince(f.reachesLimitAt, now)),
                  });
            return (
              <Table.Tr key={`${f.kind}/${f.bucket ?? ''}`}>
                <Table.Td>{target}</Table.Td>
                <Table.Td>
                  {f.limit === undefined
                    ? formatBytes(f.current, locale)
                    : `${formatBytes(f.current, locale)} / ${formatBytes(f.limit, locale)}`}
                </Table.Td>
                <Table.Td>
                  {t('monitoring.insights.perDay', {
                    size: `${f.slopePerDay < 0 ? '−' : '+'}${formatBytes(Math.abs(f.slopePerDay), locale)}`,
                  })}
                </Table.Td>
                <Table.Td>{reaches}</Table.Td>
                <Table.Td>
                  <Badge
                    variant="light"
                    color={confidenceColor[f.confidence]}
                    title={t('monitoring.insights.fit', {
                      r2: f.r2.toFixed(2),
                      count: f.points,
                    })}
                  >
                    {t(`monitoring.insights.confidence.${f.confidence}`)}
                  </Badge>
                </Table.Td>
              </Table.Tr>
            );
          })}
        </Table.Tbody>
      </Table>
    </Table.ScrollContainer>
  );
}

function Activity({ activity, days }: { activity: readonly InsightActivity[]; days: number }) {
  const { t, i18n } = useTranslation();
  const locale = i18n.resolvedLanguage;
  const now = Date.now();
  if (activity.length === 0) {
    return (
      <Text size="sm" c="dimmed">
        {t('monitoring.insights.noActivity')}
      </Text>
    );
  }
  return (
    <Table.ScrollContainer minWidth={640}>
      <Table striped aria-label={t('monitoring.insights.activity', { count: days })}>
        <Table.Thead>
          <Table.Tr>
            <Table.Th>{t('monitoring.insights.col.prefix')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.size')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.reads')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.writes')}</Table.Th>
            <Table.Th>{t('monitoring.insights.col.lastRead')}</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {activity.map((a) => (
            <Table.Tr key={`${a.bucket}/${a.prefix}`}>
              <Table.Td>
                {a.bucket}/
                {a.prefix === '*' ? (
                  <Text span c="dimmed">
                    {t('monitoring.insights.otherPrefixes')}
                  </Text>
                ) : (
                  a.prefix
                )}
              </Table.Td>
              <Table.Td>{formatBytes(a.size, locale)}</Table.Td>
              <Table.Td>
                {formatNumber(a.reads, locale)} ({formatBytes(a.readBytes, locale)})
              </Table.Td>
              <Table.Td>
                {formatNumber(a.writes, locale)} ({formatBytes(a.writeBytes, locale)})
              </Table.Td>
              <Table.Td>
                {a.lastRead === undefined
                  ? t('monitoring.insights.never')
                  : daysSince(a.lastRead, now) <= 0
                    ? t('monitoring.insights.today')
                    : t('monitoring.insights.daysAgo', { count: daysSince(a.lastRead, now) })}
              </Table.Td>
            </Table.Tr>
          ))}
        </Table.Tbody>
      </Table>
    </Table.ScrollContainer>
  );
}

/**
 * Insights (D-MON-04, docs/proposals/insights.md): what the deployment
 * learned of its use, as suggestions the operator approves (a transition
 * rule opens prefilled in the lifecycle editor of the bucket, nothing is
 * changed here) and as forecasts of the used space.
 */
export function InsightsTab() {
  const { t } = useTranslation();
  const { monitoring } = useServices();
  const query = useQuery({ queryKey: insightsKey, queryFn: () => monitoring.insights() });

  if (query.isPending) return <Skeleton height={320} />;
  if (query.isError) {
    if (isApiError(query.error) && query.error.status === 501) {
      return (
        <Alert color="gray" variant="light" role="alert">
          {t('monitoring.insights.disabled')}
        </Alert>
      );
    }
    return <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />;
  }
  const report = query.data;
  return (
    <Stack gap="lg">
      <Group justify="space-between" align="flex-start" wrap="wrap">
        <Text size="sm" c="dimmed" maw={720}>
          {t('monitoring.insights.description')}
        </Text>
        <Button
          variant="default"
          leftSection={<IconRefresh size={16} />}
          loading={query.isFetching}
          onClick={() => void query.refetch()}
        >
          {t('monitoring.insights.refresh')}
        </Button>
      </Group>
      <Learning report={report} />
      <Stack gap="sm" component="section" aria-labelledby="insights-suggestions">
        <Title order={4} id="insights-suggestions">
          {t('monitoring.insights.suggestions')}
        </Title>
        {report.suggestions.length === 0 ? (
          <Text size="sm" c="dimmed">
            {t('monitoring.insights.noSuggestions')}
          </Text>
        ) : (
          report.suggestions.map((s) => (
            <SuggestionCard
              key={`${s.kind}/${s.bucket}/${s.prefix}/${s.ruleId ?? ''}`}
              s={s}
              tiers={report.tiers}
            />
          ))
        )}
      </Stack>
      <Stack gap="sm" component="section" aria-labelledby="insights-forecasts">
        <Title order={4} id="insights-forecasts">
          {t('monitoring.insights.forecasts')}
        </Title>
        <Forecasts forecasts={report.forecasts} />
      </Stack>
      <Stack gap="sm" component="section" aria-labelledby="insights-activity">
        <Title order={4} id="insights-activity">
          {t('monitoring.insights.activity', { count: report.coldAfterDays })}
        </Title>
        <Activity activity={report.activity} days={report.coldAfterDays} />
      </Stack>
    </Stack>
  );
}

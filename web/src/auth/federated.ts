import type { Session } from '@/services';

/**
 * A session opened through an identity provider (OpenID Connect, LDAP). Its
 * principal has no IAM user, so it cannot own the service account of a
 * managed share link: it shares with raw presigned links only.
 */
export function isFederatedSession(session: Session | null): boolean {
  return (session?.identity.provider ?? '') !== '';
}

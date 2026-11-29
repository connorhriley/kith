/** Replace capability values before text is stored or returned to a client. */
export function redactSecrets(text: string, secrets: Array<string | null | undefined>): string {
  let out = text;
  for (const secret of secrets) {
    if (!secret || secret.length < 8) continue;
    if (!out.includes(secret)) continue;
    out = out.split(secret).join('[redacted]');
  }
  return out;
}

export function sessionSecrets(env: NodeJS.ProcessEnv = process.env): string[] {
  return [env.KITH_SESSION_TOKEN].filter((value): value is string => typeof value === 'string' && value.length >= 8);
}

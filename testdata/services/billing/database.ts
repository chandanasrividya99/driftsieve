export interface BillingDBConfig {
  host: string;
  maxPoolSize: number;
}

export function loadBillingDBConfig(config: {
  db: { pool: { maxSize: number } };
}): BillingDBConfig {
  const envMax = process.env.DB_POOL_MAXSIZE;
  return {
    host: process.env.DB_HOST ?? "localhost",
    maxPoolSize: envMax ? Number(envMax) : config.db.pool.maxSize,
  };
}

import os
from typing import Dict


def create_worker_runtime(config: Dict[str, str]) -> dict:
    """Initialize background job worker runtime settings."""
    return {
        "db_pool_max_size": int(os.getenv("DB_POOL_MAX_SIZE", "25")),
        "http_timeout": config.get("http.timeout", "5s"),
        "log_level": os.getenv("LOGGING_LEVEL", "info"),
    }

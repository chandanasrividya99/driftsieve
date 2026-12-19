from typing import Mapping


def build_pool_options(props: Mapping[str, str]) -> dict:
    """Configure SQLAlchemy connection pool sizing for worker processes."""
    return {
        "pool_size": int(props["db.pool.maxSize"]),
    }

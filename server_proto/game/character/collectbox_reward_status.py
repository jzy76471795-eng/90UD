"""Native client effect records for the collection box's attack bonus."""

INDEPENDENT_REWARD_IDS = (29060, 29061, 29062, 29063)
EQUIPMENT_ATTACK_REWARD_IDS = (29064, 29065, 29066, 29067)


def _reward_ids_for(amount, step, quest_ids):
    count, remainder = divmod(int(amount), step)
    if remainder or not 0 < count < 1 << len(quest_ids):
        return ()
    return tuple(quest_id for bit, quest_id in enumerate(quest_ids) if count & (1 << bit))


def collection_attack_reward_ids(statuses):
    if not statuses:
        return ()
    independent = _reward_ids_for(statuses.get('separate attack', 0), 12, INDEPENDENT_REWARD_IDS)
    physical = statuses.get('equipment physical attack', 0)
    magical = statuses.get('equipment magical attack', 0)
    if physical == magical:
        return independent + _reward_ids_for(physical, 8, EQUIPMENT_ATTACK_REWARD_IDS)
    return independent

<?php

if (!wp_using_ext_object_cache()) {
    echo json_encode(array('ext' => false)), "\n";
    return;
}

$cached = wp_cache_get('alloptions', 'options');
if (!is_array($cached)) {
	echo json_encode(array('ext' => true, 'stale' => 0, 'names' => array(), 'repaired' => false)), "\n";
	return;
}

$autoload_values = function_exists('wp_autoload_values_to_autoload')
    ? wp_autoload_values_to_autoload()
    : array('yes');
$autoload_values = array_map('strval', (array) $autoload_values);

global $wpdb;
$autoloaded = array();
if ($autoload_values) {
    $placeholders = implode(',', array_fill(0, count($autoload_values), '%s'));
    $query = $wpdb->prepare(
        "SELECT option_name, option_value FROM {$wpdb->options} WHERE autoload IN ($placeholders)",
        $autoload_values
    );
    $rows = $wpdb->get_results($query, ARRAY_A);
} else {
    $rows = array();
}
foreach ((array) $rows as $row) {
    $name = (string) $row['option_name'];
    $autoloaded[$name] = (string) $row['option_value'];
}

$stale = array();
foreach ($cached as $name => $value) {
    $name = (string) $name;
    if (strpos($name, 'action_scheduler_lock_') === 0) {
        continue;
    }
    if (is_string($value)) {
        $cached_value = $value;
    } elseif (is_array($value) || is_object($value)) {
        $cached_value = maybe_serialize($value);
    } elseif ($value === true) {
        $cached_value = '1';
    } elseif ($value === false || $value === null) {
        $cached_value = '';
    } else {
        $cached_value = (string) $value;
    }
    if (!array_key_exists($name, $autoloaded) || $cached_value !== $autoloaded[$name]) {
        $stale[$name] = true;
    }
}
foreach ($autoloaded as $name => $_value) {
    if (strpos($name, 'action_scheduler_lock_') === 0) {
        continue;
    }
    if (!array_key_exists($name, $cached)) {
        $stale[$name] = true;
    }
}

$notoptions = wp_cache_get('notoptions', 'options');
if (is_array($notoptions)) {
    $notoption_names = array_values(array_unique(array_filter(array_map('strval', array_keys($notoptions)), function ($name) {
        return strpos($name, 'action_scheduler_lock_') !== 0;
    })));
    foreach (array_chunk($notoption_names, 500) as $name_chunk) {
        $placeholders = implode(',', array_fill(0, count($name_chunk), '%s'));
        $query = $wpdb->prepare(
            "SELECT option_name FROM {$wpdb->options} WHERE option_name IN ($placeholders)",
            $name_chunk
        );
        foreach ((array) $wpdb->get_col($query) as $name) {
            $stale[(string) $name] = true;
        }
    }
}

$names = array_keys($stale);
sort($names, SORT_STRING);
$repaired = false;
if ($stale && !empty($jabali_repair)) {
    wp_cache_delete('alloptions', 'options');
    wp_cache_delete('notoptions', 'options');
    $repaired = true;
}

echo json_encode(array(
    'ext' => true,
    'stale' => count($stale),
    'names' => array_slice($names, 0, 10),
    'repaired' => $repaired,
)), "\n";

<?php

define('ARRAY_A', 'ARRAY_A');
$GLOBALS['cached_options'] = array();
$GLOBALS['notoptions'] = array();
$GLOBALS['db_rows'] = array();
$GLOBALS['db_names'] = array();
$GLOBALS['cache_deleted'] = array();
function wp_using_ext_object_cache() { return true; }
function wp_cache_get($key, $group) {
	return $key === 'alloptions' ? $GLOBALS['cached_options'] : $GLOBALS['notoptions'];
}
function wp_cache_delete($key, $group) { $GLOBALS['cache_deleted'][] = array($key, $group); }
function maybe_serialize($value) { return serialize($value); }
class StaleOptionsTestDB {
	public $options = 'wp_options';
	public function prepare($query, $values) { return $query; }
	public function get_results($query, $format) { return $GLOBALS['db_rows']; }
	public function get_col($query) { return $GLOBALS['db_names']; }
}
$GLOBALS['wpdb'] = new StaleOptionsTestDB();

function stale_options_run($cached, $rows, $notoptions = array(), $dbNames = array(), $repair = false) {
	$GLOBALS['cached_options'] = $cached;
	$GLOBALS['db_rows'] = $rows;
	$GLOBALS['notoptions'] = $notoptions;
	$GLOBALS['db_names'] = $dbNames;
	$GLOBALS['cache_deleted'] = array();
	$jabali_repair = $repair;
	ob_start();
	include __DIR__ . '/wp_stale_options.php';
	return json_decode(trim(ob_get_clean()), true);
}

$lock = 'action_scheduler_lock_async-request-runner';
$result = stale_options_run(array($lock => 'cached'), array(array('option_name' => $lock, 'option_value' => 'database')));
if ($result['stale'] !== 0 || $result['repaired'] !== false) {
	fwrite(STDERR, "lock drift counted as stale\n"); exit(1);
}

$result = stale_options_run(
	array($lock => 'cached', 'blogname' => 'old'),
	array(array('option_name' => $lock, 'option_value' => 'database'), array('option_name' => 'blogname', 'option_value' => 'new')),
	array(), array(), true
);
if ($result['stale'] !== 1 || $result['names'] !== array('blogname') || !$result['repaired']) {
	fwrite(STDERR, "real option drift did not remain repairable: " . json_encode($result) . "\n"); exit(1);
}

$result = stale_options_run(array(), array(array('option_name' => $lock, 'option_value' => 'database')), array($lock => true), array($lock));
if ($result['stale'] !== 0 || $result['repaired'] !== false) {
	fwrite(STDERR, "lock in notoptions counted as stale\n"); exit(1);
}
echo "3 stale-option lock tests passed\n";

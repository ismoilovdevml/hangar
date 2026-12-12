import { describe, expect, it } from 'vitest';
import { compareScala, scalaBuild } from './scala';

describe('Scala cross-builds', () => {
  it('reads the Scala version off an artifact id', () => {
    expect(scalaBuild('spark-etl_2.13')).toEqual({ base: 'spark-etl', scala: '2.13' });
    expect(scalaBuild('cats-core_3')).toEqual({ base: 'cats-core', scala: '3' });
    expect(scalaBuild('sbt-assembly_2.12_1.0')).toBeNull();
    expect(scalaBuild('guava')).toBeNull();
    expect(scalaBuild('lib_2.9')).toBeNull();
  });
  it('orders Scala versions', () => {
    expect(['3', '2.13', '2.12'].sort(compareScala)).toEqual(['2.12', '2.13', '3']);
  });
});

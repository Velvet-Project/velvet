import React from 'react';
import { t } from '@lingui/core/macro';
import DirectoryValuePicker from './DirectoryValuePicker';
import {
  getGenderOptions,
  getEyeColorOptions,
  getHairColorOptions,
} from '../../../utils/performerFilterData';

type MetadataKey = 'gender' | 'country' | 'ethnicity' | 'eyeColor' | 'hairColor';
export default function PerformerDirectoryFilters({
  selected,
  changeMetadataFilter,
}: {
  selected: Record<MetadataKey, string[]>;
  changeMetadataFilter: (key: MetadataKey, values: string[]) => void;
}) {
  return (
    <>
      {' '}
      <DirectoryValuePicker
        label={t`Gender`}
        selected={selected.gender}
        options={getGenderOptions()}
        onChange={(values) => changeMetadataFilter('gender', values)}
      />
      <DirectoryValuePicker
        label={t`Country`}
        selected={selected.country}
        onChange={(values) => changeMetadataFilter('country', values)}
      />
      <DirectoryValuePicker
        label={t`Ethnicity`}
        selected={selected.ethnicity}
        onChange={(values) => changeMetadataFilter('ethnicity', values)}
      />
      <DirectoryValuePicker
        label={t`Eye color`}
        selected={selected.eyeColor}
        options={getEyeColorOptions()}
        onChange={(values) => changeMetadataFilter('eyeColor', values)}
      />
      <DirectoryValuePicker
        label={t`Hair color`}
        selected={selected.hairColor}
        options={getHairColorOptions()}
        onChange={(values) => changeMetadataFilter('hairColor', values)}
      />
    </>
  );
}

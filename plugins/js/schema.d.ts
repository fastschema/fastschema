export interface FieldEnum {
  value: string;
  label: string;
}

export interface FieldRelation {
  schema: string;
  field: string;
  type: 'o2o' | 'o2m' | 'm2m';
  owner?: boolean;
  fk_columns?: {
    [key: string]: string;
  } | null;
  junction_table?: string;
  optional?: boolean;
}

export interface FieldDB {
  attr?: string;
  collation?: string;
  increment?: boolean;
  key?: string;
}

/** Rules for the values of a field. A rule that is not set accepts every value. */
export interface FieldValidation {
  /** Minimum number of characters, for string and text fields. */
  min_length?: number;
  /** Maximum number of characters, for string and text fields. */
  max_length?: number;
  /** Smallest value, for number fields. */
  min?: number;
  /** Largest value, for number fields. */
  max?: number;
  /** Regular expression of Go (RE2) that a string or text must contain a match of. */
  pattern?: string;
  /** Refuse strings and texts that are empty or only white space. */
  not_empty?: boolean;
  /** Replaces the text of the error for the pattern. */
  message?: string;
}

export interface SchemaFormZoneField {
  field: string;
  renderer?: string;
  options?: Record<string, any>;
}

export type FieldType = 'bool' | 'time' | 'json' | 'uuid' | 'bytes' | 'enum' | 'string' | 'text' | 'int' | 'int8' | 'int16' | 'int32' | 'int64' | 'uint' | 'uint8' | 'uint16' | 'uint32' | 'uint64' | 'float32' | 'float64' | 'relation' | 'file';

export interface Field {
  type: FieldType | string;
  name: string;
  multiple?: boolean;
  is_system_field?: boolean;
  is_locked?: boolean;
  server_name?: string;
  label: string;
  size?: number;
  unique?: boolean;
  optional?: boolean;
  default?: any;
  sortable?: boolean;
  filterable?: boolean;
  db?: FieldDB | null;
  enums?: FieldEnum[];
  relation?: FieldRelation;
  validation?: FieldValidation;
}

export interface SchemaRawData {
  name: string;
  namespace: string;
  label_field: string;
  fields: Field[];
  disable_timestamp?: boolean;
  is_system_schema?: boolean;
  is_junction_schema?: boolean;
}

export interface SchemaUpdateData {
  schema: SchemaRawData;
  rename_fields?: RenameItem[];
  rename_tables?: RenameItem[];
}

export interface RenameItem {
  from: string,
  to: string,
}

export interface FsEntity {
  Set: (name: string, value: any) => FsEntity;
  Get: <T = any>(name: string) => T;
  ToJSON: () => string;
  ToMap: () => Record<string, any>;
}

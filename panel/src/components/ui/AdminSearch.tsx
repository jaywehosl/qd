import { useRef } from 'react';
import { useTranslation } from 'react-i18next';
import { CloseOutlined, SearchOutlined } from '@ant-design/icons';
import { Input } from '@/components/ds';

interface Props {
  value: string;
  onChange: (value: string) => void;
  label: string;
}

export function AdminSearch({ value, onChange, label }: Props) {
  const { t } = useTranslation();
  const field = useRef<HTMLInputElement>(null);

  function clear() {
    onChange('');
    field.current?.focus();
  }

  return (
    <div className="toolbar-search admin-search">
      <SearchOutlined className="toolbar-search__icon" />
      <Input
        ref={field}
        type="search"
        autoComplete="off"
        spellCheck={false}
        enterKeyHint="search"
        aria-label={label}
        placeholder={label}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing) return;
          if (e.key === 'Enter') e.currentTarget.blur();
          if (e.key === 'Escape' && value) { e.preventDefault(); clear(); }
        }}
      />
      {value && (
        <button type="button" className="mc-icon" aria-label={t('adminSearch.clear')} onClick={clear}>
          <CloseOutlined />
        </button>
      )}
    </div>
  );
}

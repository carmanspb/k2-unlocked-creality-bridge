"""Allowed synthetic Moonraker object queries."""

import re

CFS_FIELDS = 'api_version,api_revision,data_ready,driver_ready,boxes,slots,loaded_slot'

CFS_PRINT_FIELDS = CFS_FIELDS + ',print_mapping_version,print_info'

STOCK_FIELDS='filament,state,auto_refill,enable,filament_useup,same_material,map,T1,T2,T3,T4'

AUTO_FIELDS=CFS_FIELDS+','+STOCK_FIELDS

STRING_FIELDS=('state','filament','temperature','dry_and_humidity','filament_detected',
               'measuring_wheel','version','sn','mode','type','slot_rfid_scrap')

ARRAY_FIELDS=('vender','remain_len','color_value','material_type','change_color_num')

CFS_RFID_FIELDS = 'rfid_insert_reading_enabled,rfid_startup_reading_enabled'

CFS_SETTINGS_QUERY = 'api_version,api_revision,data_ready,driver_ready,runout_swap_enabled'

JOB_QUERY = {'print_stats': 'state,filename,print_duration,info',
             'virtual_sdcard': 'progress'}

BASE_HEATERS = {'extruder': ('nozzleTemp', 'nozzleTemp2'),
                'heater_bed': ('bedTemp', 'bedTemp2')}

def valid_status_query(params):
    if not isinstance(params, dict) or not params or len(params) > 16:
        return False
    for name, fields in params.items():
        if name=='webhooks':
            if fields!='state':return False
            continue
        if name == 'gcode_macro PRINTER_PARAM':
            if (not isinstance(fields,str) or not fields or fields != ','.join(sorted(set(fields.split(','))))
                    or not set(fields.split(',')) <= {'fan0_min','fan1_min','fan2_min'}):return False
            continue
        if name == 'toolhead':
            if fields != 'homed_axes':return False
            continue
        if name == 'gcode_move':
            if fields not in ('speed_factor,gcode_position','extrude_factor',
                              'speed_factor,gcode_position,extrude_factor',
                              'gcode_position,absolute_coordinates'):return False
            continue
        if isinstance(name,str) and re.fullmatch(r'output_pin [A-Za-z0-9_\-]{1,64}',name):
            if fields != 'value':return False
            continue
        if name == 'fan' or (isinstance(name,str) and re.fullmatch(r'(?:fan_generic|temperature_fan) [A-Za-z0-9_\-]{1,64}',name)):
            if fields != 'speed':return False
            continue
        if name == 'box':
            if fields not in ('cloud_cfs_settings', CFS_FIELDS, STOCK_FIELDS, AUTO_FIELDS, CFS_SETTINGS_QUERY, CFS_PRINT_FIELDS,
                              CFS_FIELDS+',runout_swap_enabled', CFS_FIELDS+',runout_swap_enabled,operation',
                              CFS_FIELDS+',runout_swap_enabled,operation,filament_detected,cloud_cfs_settings', CFS_RFID_FIELDS,
                              CFS_FIELDS+',runout_swap_enabled,operation,filament_detected,'+CFS_RFID_FIELDS, AUTO_FIELDS+',runout_swap_enabled',
                              CFS_FIELDS+',runout_swap_enabled,print_mapping_version,print_info',
                              CFS_FIELDS+',runout_swap_enabled,runout',
                              CFS_FIELDS+',runout_swap_enabled,runout,operation,filament_detected,cloud_cfs_settings',
                              CFS_FIELDS+',runout_swap_enabled,runout,operation,filament_detected,'+CFS_RFID_FIELDS,
                              CFS_FIELDS+',runout_swap_enabled,runout,print_mapping_version,print_info'):
                return False
            continue
        if name in JOB_QUERY:
            if fields != JOB_QUERY[name] and (name, fields) != ('print_stats', 'state'):
                return False
            continue
        if (name not in BASE_HEATERS
                and (not isinstance(name, str)
                     or not re.fullmatch(r'heater_generic [A-Za-z0-9_\-]{1,64}', name))):
            return False
        if fields != 'temperature,target':
            return False
    return True
